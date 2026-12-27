package orders

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Change struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (c Change) validate(p auth.Principal) error {
	if c.Status != "CANCELLED" && c.Reason != "" {
		return ErrInvalid
	}
	switch c.Status {
	case "ACCEPTED", "READY":
		return p.Require(auth.Restaurant)
	case "PICKED_UP", "DELIVERED":
		return p.Require(auth.Rider)
	case "CANCELLED":
		if strings.TrimSpace(c.Reason) == "" || utf8.RuneCountInString(c.Reason) > 256 || strings.ContainsRune(c.Reason, 0) {
			return ErrInvalid
		}
		return p.Require(auth.Customer, auth.Restaurant, auth.Admin)
	case "PLACED":
		return ErrTransition
	default:
		return ErrInvalid
	}
}

// Target role and resource scope are checked separately. Only an ASSIGNED
// rider passes CheckOrder. A pending offer never grants pickup rights.
func allowed(from, to string, role auth.Role) bool {
	switch from {
	case "PLACED":
		return to == "ACCEPTED" || to == "CANCELLED"
	case "ACCEPTED":
		return to == "READY" || to == "CANCELLED" && role != auth.Customer
	case "READY":
		return to == "PICKED_UP" || to == "CANCELLED" && role == auth.Admin
	case "PICKED_UP":
		return to == "DELIVERED"
	}
	return false
}

func (s Service) Transition(ctx context.Context, p auth.Principal, id uuid.UUID, c Change, trace string) (Order, error) {
	if err := c.validate(p); err != nil {
		return Order{}, err
	}
	var result Order
	err := platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		o, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := p.Revalidate(ctx, tx); err != nil {
			return err
		}
		if err := p.CheckOrder(ctx, tx, id); err != nil {
			return err
		}
		if !allowed(o.Status, c.Status, p.Role) {
			return ErrTransition
		}
		switch c.Status {
		case "ACCEPTED":
			var paid bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM payments WHERE order_id=$1)", id).Scan(&paid); err != nil {
				return err
			}
			if !paid {
				return ErrUnpaid
			}
		case "CANCELLED", "DELIVERED":
			if err := release(ctx, tx, id, c.Status); err != nil {
				return err
			}
			if c.Status == "CANCELLED" {
				if _, err := tx.Exec(ctx, "UPDATE payments SET review_required=true WHERE order_id=$1", id); err != nil {
					return err
				}
			}
		}
		var version, generation int64
		err = tx.QueryRow(ctx, `WITH stamp AS (SELECT clock_timestamp() AS ts)
   UPDATE orders SET status=$2,status_since=stamp.ts,version=version+1,
    delivered_at=CASE WHEN $2='DELIVERED' THEN stamp.ts END,cancel_reason=NULLIF($3,''),
    dispatch_generation=dispatch_generation+CASE WHEN $2 IN ('READY','CANCELLED') THEN 1 ELSE 0 END
   FROM stamp WHERE id=$1 RETURNING version,dispatch_generation`, id, c.Status, c.Reason).Scan(&version, &generation)
		if err != nil {
			return err
		}
		o.Status = c.Status
		if err := AppendEvent(ctx, tx, o, version, o.Status, &p.ID); err != nil {
			return err
		}
		if o.Status == "READY" {
			_, err = tx.Exec(ctx, `INSERT INTO outbox(order_id,generation,kind,due_at,next_publish_at,trace_id)
    SELECT $1,$2,'MATCH',ts,ts,$3 FROM (SELECT clock_timestamp() AS ts) stamp`, id, generation, trace)
			if err != nil {
				return err
			}
		}
		result = o
		return nil
	})
	return result, err
}

// The order lock serializes reservation changes. Acquire rider then offer
// before closing the hold. Preserve any historical acceptance.
func release(ctx context.Context, tx pgx.Tx, order uuid.UUID, target string) error {
	var rider, offer uuid.UUID
	err := tx.QueryRow(ctx, `SELECT rider_id,id FROM offers WHERE order_id=$1 AND state IN ('PENDING','ASSIGNED')`, order).Scan(&rider, &offer)
	if errors.Is(err, pgx.ErrNoRows) && target == "CANCELLED" {
		return nil
	}
	if err != nil {
		return err
	}
	if err := platform.LockRows(ctx, tx, platform.Locks{Riders: []uuid.UUID{rider}, Offers: []uuid.UUID{offer}}); err != nil {
		return err
	}
	state := "CANCELLED"
	if target == "DELIVERED" {
		state = "COMPLETED"
	}
	tag, err := tx.Exec(ctx, `UPDATE offers SET state=$2,closed_at=clock_timestamp()
  WHERE id=$1 AND (state='ASSIGNED' OR (state='PENDING' AND $2='CANCELLED'))`, offer, state)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrTransition
	}
	if err != nil {
		return err
	}
	// Rider lock serializes route release. The remaining order keeps its
	// assignment and resumes a direct route without touching its order row.
	_, err = tx.Exec(ctx, `WITH closed AS (
 UPDATE routes SET closed_at=clock_timestamp()
 WHERE rider_id=$1 AND closed_at IS NULL AND id IN (
 SELECT route_id FROM route_stops WHERE order_id=$2 AND released_at IS NULL)
 RETURNING id,closed_at)
 UPDATE route_stops SET released_at=closed.closed_at FROM closed WHERE route_id=closed.id`, rider, order)
	return err
}
