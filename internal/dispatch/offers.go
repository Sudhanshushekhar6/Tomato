package dispatch

import (
	"context"
	"errors"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrUnavailable = errors.New("offer unavailable")

type Offer struct {
	ID    uuid.UUID `json:"offer_id"`
	Order uuid.UUID `json:"order_id"`
}

func (s *Service) Offers(ctx context.Context, p auth.Principal, rider uuid.UUID) ([]Offer, error) {
	if err := p.CheckRider(rider); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT id,order_id FROM offers WHERE rider_id=$1
 AND state='PENDING' AND expires_at>clock_timestamp()
 AND (paired_order_id IS NULL OR EXISTS(SELECT FROM orders WHERE id=offers.paired_order_id AND status='READY'))
 ORDER BY expires_at,id`, rider)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]Offer{}, rows, pgx.RowToStructByPos[Offer])
}

type hold struct{ ID, Order, Rider uuid.UUID }

func (h hold) lock(ctx context.Context, tx pgx.Tx) error {
	return platform.LockRows(ctx, tx, platform.Locks{Riders: []uuid.UUID{h.Rider}, Offers: []uuid.UUID{h.ID}})
}

func (s *Service) Accept(ctx context.Context, p auth.Principal, rider, id uuid.UUID) (orders.Order, error) {
	if err := p.CheckRider(rider); err != nil {
		return orders.Order{}, err
	}
	h := hold{ID: id, Rider: rider}
	var pending bool
	var peer *uuid.UUID
	err := s.db.QueryRow(ctx, "SELECT order_id,state='PENDING',paired_order_id FROM offers WHERE id=$1 AND rider_id=$2", id, rider).Scan(&h.Order, &pending, &peer)
	if errors.Is(err, pgx.ErrNoRows) {
		return orders.Order{}, auth.ErrNotFound
	}
	if err != nil {
		return orders.Order{}, err
	}
	for range 3 {
		var sample riders.Observation
		if pending {
			m, err := s.presence.Latest(ctx, []uuid.UUID{rider})
			if err != nil {
				return orders.Order{}, err
			}
			sample = m[rider]
		}
		o, err := s.accept(ctx, p, h, sample, peer)
		if !errors.Is(err, errRefresh) {
			return o, err
		}
	}
	return orders.Order{}, errRefresh
}

func (s *Service) accept(ctx context.Context, p auth.Principal, h hold, sample riders.Observation, peer *uuid.UUID) (orders.Order, error) {
	var o orders.Order
	var accepted, expired, invalidated bool
	var latency int64
	err := platform.InTx(ctx, s.db, func(tx pgx.Tx) error {
		accepted, expired, invalidated = false, false, false
		if err := lockPair(ctx, tx, h.Order, peer); err != nil {
			return err
		}
		var err error
		o, err = orders.Lock(ctx, tx, h.Order)
		if err != nil {
			return err
		}
		if err = h.lock(ctx, tx); err != nil {
			return err
		}
		if err = p.Revalidate(ctx, tx); err != nil {
			return err
		}
		var state string
		var ready time.Time
		err = tx.QueryRow(ctx, `SELECT f.state,o.status_since FROM offers f JOIN orders o ON o.id=f.order_id
 WHERE f.id=$1 AND f.order_id=$2 AND f.rider_id=$3`, h.ID, h.Order, p.ID).Scan(&state, &ready)
		if err != nil {
			return err
		}
		if state == "ASSIGNED" {
			return nil
		}
		if state != "PENDING" || o.Status != "READY" {
			return ErrUnavailable
		}
		var route pair
		if peer != nil {
			route, err = s.planPair(ctx, tx, h.Rider, h.Order, peer)
			if errors.Is(err, errBusy) {
				// The original assignment moved on. Release the stale proposal
				// and commit a new generation before reporting the conflict.
				if _, err = tx.Exec(ctx, "UPDATE offers SET state='CANCELLED',closed_at=clock_timestamp() WHERE id=$1", h.ID); err != nil {
					return err
				}
				invalidated = true
				return schedule(ctx, tx, h.Order, h.ID.String(), 0)
			}
			if err != nil {
				return err
			}
		}
		if !sample.ObservedAt.IsZero() && !sample.Usable() {
			return errRefresh
		}
		if sample.Usable() {
			// Sample wall time after all waits. Use exactly that instant for the
			// deadline predicate and the immutable acceptance record.
			var at time.Time
			err = tx.QueryRow(ctx, `WITH decision AS (SELECT clock_timestamp() AS ts)
 UPDATE offers SET state='ASSIGNED',accepted_at=ts FROM decision
 WHERE id=$1 AND state='PENDING' AND ts>=issued_at AND ts<expires_at
 RETURNING accepted_at`, h.ID).Scan(&at)
			if err == nil {
				if peer != nil {
					if err := route.save(ctx, tx, h.Rider); err != nil {
						return err
					}
				}
				accepted = true
				latency = at.Sub(ready).Milliseconds()
				return event(ctx, tx, o, "ASSIGNED", &p.ID)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		expired, err = expireLocked(ctx, tx, h)
		if err != nil {
			return err
		}
		if !expired {
			return ErrUnavailable
		}
		return nil // Commit release and replacement before returning 409.
	})
	if err != nil {
		return orders.Order{}, err
	}
	if invalidated {
		return orders.Order{}, ErrUnavailable
	}
	if expired {
		s.recordExpiry(h)
		return orders.Order{}, ErrUnavailable
	}
	if accepted {
		s.metrics.Assigned.Add(1)
		s.log.Info("offer accepted", "paired", peer != nil, "order_id", h.Order, "offer_id", h.ID, "ready_to_assignment_ms", latency)
	}
	return o, nil
}

func expireLocked(ctx context.Context, tx pgx.Tx, h hold) (bool, error) {
	tag, err := tx.Exec(ctx, `WITH decision AS (SELECT clock_timestamp() AS ts)
 UPDATE offers SET state='EXPIRED',closed_at=ts FROM decision
 WHERE id=$1 AND order_id=$2 AND rider_id=$3 AND state='PENDING' AND ts>=expires_at`, h.ID, h.Order, h.Rider)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	return true, schedule(ctx, tx, h.Order, h.ID.String(), 0)
}

func (s *Service) recordExpiry(h hold) {
	s.metrics.Expired.Add(1)
	s.log.Info("offer expired", "order_id", h.Order, "offer_id", h.ID)
}

func (s *Service) expire(ctx context.Context) error {
	rows, err := s.db.Query(ctx, `SELECT id,order_id,rider_id FROM (
 SELECT id,order_id,rider_id,expires_at FROM offers WHERE state='PENDING' AND expires_at<=statement_timestamp()
 UNION ALL
 SELECT f.id,f.order_id,f.rider_id,f.expires_at FROM offers f JOIN orders o ON o.id=f.paired_order_id
 WHERE f.state='PENDING' AND f.paired_order_id IS NOT NULL AND o.status<>'READY'
 AND f.expires_at>statement_timestamp()
 ) due ORDER BY expires_at,id LIMIT 64`)
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[hold])
	if err != nil {
		return err
	}
	var last error
	for _, h := range due {
		var expired bool
		err = platform.InTx(ctx, s.db, func(tx pgx.Tx) error {
			expired = false
			tag, err := tx.Exec(ctx, "SELECT id FROM orders WHERE id=$1 FOR UPDATE SKIP LOCKED", h.Order)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if err = h.lock(ctx, tx); err != nil {
				return err
			}
			expired, err = expireLocked(ctx, tx, h)
			if err != nil || expired {
				return err
			}
			// Pickup and cancellation cannot return to READY. This read never
			// acquires a second order lock after the rider lock.
			tag, err = tx.Exec(ctx, `UPDATE offers f SET state='CANCELLED',closed_at=clock_timestamp()
 FROM orders o WHERE f.id=$1 AND f.state='PENDING' AND o.id=f.paired_order_id AND o.status<>'READY'`, h.ID)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			return schedule(ctx, tx, h.Order, h.ID.String(), 0)
		})
		if err != nil {
			last = err
		} else if expired {
			s.recordExpiry(h)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return last
}
