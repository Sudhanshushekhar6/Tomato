package orders

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalid    = errors.New("invalid order command")
	ErrKey        = errors.New("idempotency key reused")
	ErrTransition = errors.New("illegal transition")
	ErrUnpaid     = errors.New("payment required")
)

type Order struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status"`
	Total  int64     `json:"total"`
}

type Create struct {
	Restaurant uuid.UUID
	Total      int64
	Dropoff    riders.Point
}

type Service struct{ DB *pgxpool.Pool }

func (s Service) CreateOnce(ctx context.Context, p auth.Principal, key string, cmd Create) (Order, error) {
	if err := p.Require(auth.Customer); err != nil {
		return Order{}, err
	}
	if !utf8.ValidString(key) || len(key) > 128 || strings.TrimSpace(key) == "" || strings.ContainsRune(key, 0) || cmd.Restaurant == uuid.Nil || cmd.Total <= 0 || !cmd.Dropoff.Valid() {
		return Order{}, ErrInvalid
	}
	// Canonical UUID, integer money and float64 coordinates, including signed zero.
	cmd.Dropoff.Lat += 0
	cmd.Dropoff.Lng += 0
	encoded, err := json.Marshal(cmd)
	if err != nil {
		return Order{}, ErrInvalid
	}
	fingerprint := sha256.Sum256(encoded)
	initial := Order{uuid.New(), "PLACED", cmd.Total}
	result := initial
	err = platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		if err := p.Revalidate(ctx, tx); err != nil {
			return err
		}
		var id uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO create_keys(customer_id,key,fingerprint,order_id,response_json,response_status)
   VALUES($1,$2,$3,$4,$5,201) ON CONFLICT (customer_id,key) DO NOTHING RETURNING order_id`, p.ID, key, fingerprint[:], initial.ID, initial).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			// A fresh READ COMMITTED statement sees the winner after the unique-index wait.
			var stored []byte
			if err := tx.QueryRow(ctx, `SELECT fingerprint,response_json FROM create_keys WHERE customer_id=$1 AND key=$2`, p.ID, key).Scan(&stored, &result); err != nil {
				return err
			}
			if !bytes.Equal(stored, fingerprint[:]) {
				return ErrKey
			}
			return nil
		}
		if err != nil {
			return err
		}
		result = initial
		tag, err := tx.Exec(ctx, `INSERT INTO orders(id,customer_id,restaurant_id,pickup_lat,pickup_lng,drop_lat,drop_lng,total,status)
   SELECT $1,$2,r.actor_id,r.lat,r.lng,$4,$5,$6,'PLACED'
   FROM restaurants r JOIN actors a ON a.id=r.actor_id WHERE r.actor_id=$3 AND a.enabled`,
			id, p.ID, cmd.Restaurant, cmd.Dropoff.Lat, cmd.Dropoff.Lng, cmd.Total)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return auth.ErrNotFound
		}
		return AppendEvent(ctx, tx, initial, 1, "PLACED", &p.ID)
	})
	return result, err
}

// Read authorizes and reads from the same snapshot, even across a slot release.
func (s Service) Read(ctx context.Context, p auth.Principal, id uuid.UUID) (Order, error) {
	if err := p.Require(auth.Customer, auth.Restaurant, auth.Rider, auth.Admin); err != nil {
		return Order{}, err
	}
	return scan(s.DB.QueryRow(ctx, `SELECT o.id,o.status,o.total FROM orders o WHERE `+auth.OrderScope, id, p.Role, p.ID))
}

func Lock(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Order, error) {
	return scan(tx.QueryRow(ctx, `SELECT id,status,total FROM orders WHERE id=$1 FOR UPDATE`, id))
}

func scan(row pgx.Row) (Order, error) {
	var o Order
	err := row.Scan(&o.ID, &o.Status, &o.Total)
	if errors.Is(err, pgx.ErrNoRows) {
		err = auth.ErrNotFound
	}
	return o, err
}

func AppendEvent(ctx context.Context, tx pgx.Tx, o Order, version int64, kind string, actor *uuid.UUID) error {
	_, err := tx.Exec(ctx, `INSERT INTO order_events(order_id,version,kind,status,actor_id,payload,occurred_at)
 VALUES($1,$2,$3,$4,$5,$6,clock_timestamp())`, o.ID, version, kind, o.Status, actor, o)
	return err
}
