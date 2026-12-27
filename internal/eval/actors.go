package eval

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Request struct {
	Riders, Restaurants, Customers, Capacity int
	Near                                     riders.Point
}

type Actor struct {
	ID       uuid.UUID `json:"id"`
	Token    string    `json:"token"`
	Capacity int       `json:"capacity,omitempty"`
}

type Response struct {
	Riders      []Actor `json:"riders"`
	Restaurants []Actor `json:"restaurants"`
	Customers   []Actor `json:"customers"`
}

type Service struct {
	DB                  *pgxpool.Pool
	Tokens              *auth.Tokens
	Presence            riders.Presence
	MaxActors, MaxSlots int
}

var ErrInvalid = errors.New("invalid fixture request")

func (s *Service) valid(r Request) bool {
	// Subtraction and division avoid overflow on untrusted counts.
	return r.Near.Valid() && r.Riders >= 0 && r.Restaurants >= 0 && r.Customers >= 0 &&
		r.Riders <= s.MaxActors && r.Restaurants <= s.MaxActors-r.Riders &&
		r.Customers <= s.MaxActors-r.Riders-r.Restaurants && r.Capacity > 0 &&
		r.Riders <= s.MaxSlots/r.Capacity
}

func (s *Service) Create(ctx context.Context, r Request) (Response, error) {
	if !s.valid(r) {
		return Response{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	result := Response{make([]Actor, r.Riders), make([]Actor, r.Restaurants), make([]Actor, r.Customers)}
	ids := make([]uuid.UUID, 0, r.Riders+r.Restaurants+r.Customers)
	roles := make([]string, 0, cap(ids))
	pings := make([]riders.Ping, r.Riders)
	groups := []struct {
		actors []Actor
		role   auth.Role
	}{
		{result.Riders, auth.Rider}, {result.Restaurants, auth.Restaurant}, {result.Customers, auth.Customer},
	}
	for _, group := range groups {
		for i := range group.actors {
			id := uuid.New()
			ids = append(ids, id)
			roles = append(roles, string(group.role))
			a := &group.actors[i]
			a.ID = id
			if group.role == auth.Rider {
				a.Capacity = r.Capacity
				// Spread riders up to about 110 m from the pickup, including near GEO limits.
				angle := 2 * math.Pi * float64(i) / float64(r.Riders)
				pings[i] = riders.Ping{Rider: id, Point: riders.Point{
					Lat: max(-85.05112878, min(85.05112878, r.Near.Lat+0.001*math.Sin(angle))),
					Lng: max(-180, min(180, r.Near.Lng+0.001*math.Cos(angle))),
				}}
			}
		}
	}
	if len(ids) == 0 {
		return result, nil
	}

	// Stage the entire set disabled. Signing failures abort the same transaction.
	err := platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO actors(id,role,enabled)
 SELECT id,role,false FROM unnest($1::uuid[],$2::text[]) AS a(id,role)`, ids, roles); err != nil {
			return err
		}
		if r.Restaurants > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO restaurants(actor_id,lat,lng)
 SELECT unnest($1::uuid[]),$2,$3`, ids[r.Riders:r.Riders+r.Restaurants], r.Near.Lat, r.Near.Lng); err != nil {
				return err
			}
		}
		if r.Riders > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO riders(actor_id) SELECT unnest($1::uuid[])`, ids[:r.Riders]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO rider_slots(rider_id,slot_no)
 SELECT id,n FROM unnest($1::uuid[]) AS id CROSS JOIN generate_series(1,$2::integer) AS n`, ids[:r.Riders], r.Capacity); err != nil {
				return err
			}
		}
		for _, group := range groups {
			for i := range group.actors {
				a := &group.actors[i]
				token, err := s.Tokens.Issue(auth.Principal{ID: a.ID, Role: group.role, Version: 1})
				if err != nil {
					return err
				}
				a.Token = token
			}
		}
		return nil
	})
	if err != nil {
		return Response{}, err
	}

	// No Redis I/O under SQL locks. Partial pipelines cannot make actors usable.
	err = s.Presence.Record(ctx, pings)
	if err == nil {
		err = platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, "UPDATE actors SET enabled=true WHERE id=ANY($1) AND NOT enabled", ids)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != int64(len(ids)) {
				return errors.New("incomplete activation")
			}
			return nil
		})
	}
	if err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		_ = s.Presence.Discard(cleanup, pings)
		return Response{}, err
	}
	return result, nil
}
