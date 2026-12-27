package dispatch

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	errBusy     = errors.New("candidate unavailable")
	errRefresh  = errors.New("refresh observation")
	errObsolete = errors.New("work no longer outstanding")
)

type work struct {
	ID, Order  uuid.UUID
	Generation int64
	Trace      string
}

const eligible = `o.status='READY' AND EXISTS(SELECT FROM payments WHERE order_id=o.id)
 AND NOT EXISTS(SELECT FROM offers WHERE order_id=o.id AND (state IN ('PENDING','ASSIGNED') OR accepted_at IS NOT NULL))`

// Schedule only under the order lock. Exhaustion advances the search round,
// while expiration, reconciliation and operator replay keep the same round.
func schedule(ctx context.Context, tx pgx.Tx, id uuid.UUID, trace string, delay time.Duration) error {
	_, err := tx.Exec(ctx, `WITH advanced AS (
 UPDATE orders SET dispatch_generation=dispatch_generation+1,
 search_round=search_round+$2::integer,empty_searches=empty_searches+$2::integer
 WHERE id=$1 AND status='READY' RETURNING id,dispatch_generation),
 stamp AS (SELECT clock_timestamp()+$3::bigint*interval '1 millisecond' AS due)
 INSERT INTO outbox(order_id,generation,kind,due_at,next_publish_at,trace_id)
 SELECT id,dispatch_generation,'MATCH',due,due,$4 FROM advanced CROSS JOIN stamp`,
		id, increment(delay > 0), delay.Milliseconds(), trace)
	return err
}

func increment(b bool) int {
	if b {
		return 1
	}
	return 0
}

func consume(ctx context.Context, tx pgx.Tx, w work) error {
	tag, err := tx.Exec(ctx, `UPDATE outbox SET consumed_at=clock_timestamp(),lease_until=NULL,lease_token=NULL
 WHERE id=$1 AND order_id=$2 AND generation=$3 AND consumed_at IS NULL AND dead_at IS NULL AND due_at<=clock_timestamp()`, w.ID, w.Order, w.Generation)
	if err == nil && tag.RowsAffected() != 1 {
		return errObsolete
	}
	return err
}

// Match tries one rider per transaction. Each wait or failed candidate
// releases every lock before the next Redis call.
func (s *Service) match(ctx context.Context, w work) error {
	var pickup riders.Point
	var round int
	var current bool
	err := s.db.QueryRow(ctx, `SELECT pickup_lat,pickup_lng,search_round,dispatch_generation=$2 AND `+eligible+` FROM orders o WHERE id=$1`, w.Order, w.Generation).Scan(&pickup.Lat, &pickup.Lng, &round, &current)
	if err != nil {
		return err
	}
	if current {
		search := s.presence
		attempted := map[uuid.UUID]bool{}
		for limit := 16; ; limit *= 2 {
			candidates, err := search.Nearby(ctx, pickup, w.Order, round, limit)
			if err != nil {
				return err
			}
			for _, c := range candidates {
				if attempted[c.Rider] {
					continue
				}
				attempted[c.Rider] = true
				err = s.tryRider(ctx, w, c.Rider, pickup, search.RadiusKM)
				if !errors.Is(err, errBusy) {
					return err
				}
				s.metrics.Conflicts.Add(1)
			}
			if len(candidates) < limit {
				if search.RadiusKM < 8 && s.surge.hot(pickup) {
					search.RadiusKM = 8
					continue
				}
				break
			}
		}
	}
	return s.decide(ctx, w, uuid.Nil, riders.Observation{})
}

func (s *Service) tryRider(ctx context.Context, w work, id uuid.UUID, origin riders.Point, radius float64) error {
	for range 3 {
		samples, err := s.presence.Latest(ctx, []uuid.UUID{id})
		if err != nil {
			return err
		}
		sample, ok := samples[id]
		if !ok || riders.DistanceKM(origin, sample.Point) > radius {
			return errBusy
		}
		err = s.decide(ctx, w, id, sample)
		var pg *pgconn.PgError
		if errors.Is(err, errRefresh) || errors.As(err, &pg) && (pg.Code == "55P03" || pg.Code == "23505") {
			continue
		}
		return err
	}
	return errRefresh
}

func (s *Service) decide(ctx context.Context, w work, rider uuid.UUID, sample riders.Observation) error {
	var outcome string
	var waitMS int64
	var first bool
	err := platform.InTx(ctx, s.db, func(tx pgx.Tx) error {
		outcome = ""
		var peer *uuid.UUID
		if s.batching && rider != uuid.Nil {
			var err error
			peer, err = discover(ctx, tx, rider, w.Order)
			if err != nil {
				return err
			}
		}
		o, err := orders.Lock(ctx, tx, w.Order)
		if err != nil {
			return err
		}
		var valid bool
		var round, misses int
		var ready time.Time
		err = tx.QueryRow(ctx, `SELECT dispatch_generation=$2 AND `+eligible+` AND EXISTS(
 SELECT FROM outbox WHERE id=$3 AND order_id=o.id AND generation=$2 AND dead_at IS NULL AND consumed_at IS NULL),
 search_round,empty_searches,status_since,NOT EXISTS(SELECT FROM offers WHERE order_id=o.id)
 FROM orders o WHERE id=$1`, w.Order, w.Generation, w.ID).Scan(&valid, &round, &misses, &ready, &first)
		if err != nil {
			return err
		}
		if !valid {
			return consume(ctx, tx, w)
		}
		if rider == uuid.Nil {
			if err := consume(ctx, tx, w); err != nil {
				return err
			}
			if misses == 0 {
				if err := event(ctx, tx, o, "NO_RIDER", nil); err != nil {
					return err
				}
			}
			outcome = "waiting"
			delay := min(15*time.Second, (2*time.Second<<min(misses, 3))+time.Duration(rand.IntN(500))*time.Millisecond)
			return schedule(ctx, tx, o.ID, w.Trace, delay)
		}
		if err := platform.LockRows(ctx, tx, platform.Locks{Riders: []uuid.UUID{rider}}); err != nil {
			return err
		}
		// New statement after waiting for the rider. A PENDING hold remains
		// occupied until explicitly closed, even after its wall-clock deadline.
		var slot int
		err = tx.QueryRow(ctx, `SELECT s.slot_no FROM rider_slots s JOIN actors a ON a.id=s.rider_id
 WHERE s.rider_id=$1 AND a.enabled
 AND NOT EXISTS(SELECT FROM routes WHERE rider_id=$1 AND closed_at IS NULL)
 AND NOT EXISTS(SELECT FROM offers WHERE rider_id=$1 AND state='PENDING' AND paired_order_id IS NOT NULL)
 AND (NOT $4::boolean OR NOT EXISTS(SELECT FROM offers WHERE rider_id=$1 AND state IN ('PENDING','ASSIGNED')))
 AND NOT EXISTS(SELECT FROM offers WHERE order_id=$2 AND search_round=$3 AND rider_id=$1)
 AND NOT EXISTS(SELECT FROM offers WHERE rider_id=$1 AND slot_no=s.slot_no AND state IN ('PENDING','ASSIGNED'))
 ORDER BY s.slot_no LIMIT 1 FOR SHARE OF a`, rider, w.Order, round, s.batching && peer == nil).Scan(&slot)
		if errors.Is(err, pgx.ErrNoRows) {
			return errBusy
		}
		if err != nil {
			return err
		}
		if peer != nil {
			if _, err := s.planPair(ctx, tx, rider, w.Order, peer); err != nil {
				return err
			}
		}
		if !sample.Usable() {
			return errRefresh
		}
		var issued time.Time
		err = tx.QueryRow(ctx, `WITH stamp AS (SELECT clock_timestamp() AS ts)
 INSERT INTO offers(order_id,rider_id,slot_no,search_round,state,issued_at,expires_at,paired_order_id)
 SELECT $1,$2,$3,$4,'PENDING',ts,ts+interval '30 seconds',$5 FROM stamp RETURNING issued_at`, w.Order, rider, slot, round, peer).Scan(&issued)
		if err != nil {
			return err
		}
		if misses > 0 {
			if _, err := tx.Exec(ctx, "UPDATE orders SET empty_searches=0 WHERE id=$1", w.Order); err != nil {
				return err
			}
			if err := event(ctx, tx, o, "SEARCH_RESUMED", nil); err != nil {
				return err
			}
		}
		outcome = "offered"
		waitMS = issued.Sub(ready).Milliseconds()
		return consume(ctx, tx, w)
	})
	if errors.Is(err, errObsolete) {
		return nil
	}
	if err != nil {
		return err
	}
	switch outcome {
	case "waiting":
		s.metrics.Retries.Add(1)
	case "offered":
		s.metrics.Offers.Add(1)
	}
	if outcome != "" {
		s.log.Info("dispatch decision", "order_id", w.Order, "event_id", w.ID, "generation", w.Generation, "outcome", outcome, "first_offer", first && outcome == "offered", "ready_to_offer_ms", waitMS)
	}
	return nil
}

func event(ctx context.Context, tx pgx.Tx, o orders.Order, kind string, actor *uuid.UUID) error {
	var v int64
	if err := tx.QueryRow(ctx, "UPDATE orders SET version=version+1 WHERE id=$1 RETURNING version", o.ID).Scan(&v); err != nil {
		return err
	}
	return orders.AppendEvent(ctx, tx, o, v, kind, actor)
}
