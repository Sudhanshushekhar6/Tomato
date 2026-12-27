package dispatch

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

type lease struct {
	work
	Token    uuid.UUID
	Failures int
}

// A short SQL transaction leases only outbox rows. No Redis I/O until commit.
func (s *Service) claim(ctx context.Context) ([]lease, error) {
	var page []lease
	due := `SELECT id FROM outbox WHERE consumed_at IS NULL AND dead_at IS NULL
 AND next_publish_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 ORDER BY next_publish_at,id LIMIT 32 FOR UPDATE SKIP LOCKED`
	var args []any
	if zones := s.surge.priority(); len(zones) > 0 {
		// The join supplies priority only. Lock outbox rows exclusively.
		due = `SELECT b.id FROM outbox b JOIN orders o ON o.id=b.order_id
 WHERE b.consumed_at IS NULL AND b.dead_at IS NULL
 AND b.next_publish_at<=statement_timestamp() AND (b.lease_until IS NULL OR b.lease_until<=statement_timestamp())
 ORDER BY CASE WHEN o.status='READY' AND (` + pickupZone + `)=ANY($1::int[]) THEN o.status_since END NULLS LAST,
 b.next_publish_at,b.id LIMIT 32 FOR UPDATE OF b SKIP LOCKED`
		args = append(args, zones)
	}
	err := platform.InTx(ctx, s.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH due AS (`+due+`)
 UPDATE outbox b SET lease_token=gen_random_uuid(),lease_until=clock_timestamp()+interval '5 seconds',
 attempts=attempts+1 FROM due WHERE b.id=due.id
 RETURNING b.id,b.order_id,b.generation,b.trace_id,b.lease_token,b.publish_failures`, args...)
		if err != nil {
			return err
		}
		page, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (lease, error) {
			var l lease
			err := row.Scan(&l.ID, &l.Order, &l.Generation, &l.Trace, &l.Token, &l.Failures)
			return l, err
		})
		return err
	})
	return page, err
}

func (w work) envelope(stream string) *redis.XAddArgs {
	return &redis.XAddArgs{Stream: stream, Values: map[string]any{
		"outbox_id": w.ID.String(), "order_id": w.Order.String(), "generation": strconv.FormatInt(w.Generation, 10), "trace_id": w.Trace}}
}

type publication struct {
	lease
	ok bool
}

// Send a page in one PostgreSQL round trip after XADD. Every update still
// checks its own lease. An uncertain result is safe to republish on expiry.
func (s *Service) finish(ctx context.Context, results []publication) error {
	slices.SortFunc(results, func(a, b publication) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	var batch pgx.Batch
	for _, l := range results {
		ok := l.ok
		delay := 30 * time.Second
		if !ok {
			delay = min(delay, (time.Second<<min(l.Failures, 5))+time.Duration(rand.IntN(500))*time.Millisecond)
			s.metrics.PublishErrors.Add(1)
			s.log.Warn("outbox publish failed", "event_id", l.ID, "attempt", l.Failures+1, "retry_ms", delay.Milliseconds())
		}
		batch.Queue(`UPDATE outbox SET lease_token=NULL,lease_until=NULL,
 next_publish_at=greatest(due_at,clock_timestamp()+$3::bigint*interval '1 millisecond'),
 published_at=CASE WHEN $4 THEN clock_timestamp() ELSE published_at END,
 publish_failures=CASE WHEN $4 THEN 0 ELSE publish_failures+1 END,
 last_error_code=CASE WHEN NOT $4 THEN 'PUBLISH' WHEN payload_failures>0 THEN 'PAYLOAD' END
 WHERE id=$1 AND lease_token=$2 AND consumed_at IS NULL AND dead_at IS NULL`, l.ID, l.Token, delay.Milliseconds(), ok)
	}
	return s.db.SendBatch(ctx, &batch).Close()
}

func (s *Service) relay(ctx context.Context) error {
	page, err := s.claim(ctx)
	if err != nil || len(page) == 0 {
		return err
	}
	cmds := make([]*redis.StringCmd, len(page))
	_, pipelineErr := s.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, l := range page {
			cmds[i] = pipe.XAdd(ctx, l.envelope(s.stream))
		}
		return nil
	})
	results := make([]publication, len(page))
	for i, l := range page {
		results[i] = publication{l, cmds[i].Err() == nil && cmds[i].Val() != ""}
	}
	if err := s.finish(ctx, results); err != nil {
		return err
	}
	return pipelineErr
}

var errPayload = errors.New("invalid dispatch envelope")

func (s *Service) process(ctx context.Context, m redis.XMessage) error {
	raw, _ := m.Values["outbox_id"].(string)
	id, parseErr := uuid.Parse(raw)
	if parseErr != nil || id == uuid.Nil {
		_, err := s.db.Exec(ctx, `INSERT INTO dispatch_quarantine(stream_id,reason)
 VALUES($1,'INVALID_ID') ON CONFLICT DO NOTHING`, m.ID)
		if err == nil {
			s.log.Error("malformed dispatch entry quarantined", "stream_id", m.ID)
		}
		return err
	}
	var w work
	var due bool
	err := s.db.QueryRow(ctx, `SELECT id,order_id,generation,trace_id,due_at<=clock_timestamp()
 FROM outbox WHERE id=$1 AND dead_at IS NULL AND consumed_at IS NULL`, id).Scan(&w.ID, &w.Order, &w.Generation, &w.Trace, &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !due {
		return errObsolete
	}
	if m.Values["order_id"] != w.Order.String() || m.Values["generation"] != strconv.FormatInt(w.Generation, 10) || m.Values["trace_id"] != w.Trace {
		var dead bool
		err = s.db.QueryRow(ctx, `UPDATE outbox SET payload_failures=payload_failures+1,
 last_error_code='PAYLOAD',dead_at=CASE WHEN payload_failures>=4 THEN clock_timestamp() END
 WHERE id=$1 AND dead_at IS NULL AND consumed_at IS NULL RETURNING dead_at IS NOT NULL`, id).Scan(&dead)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !dead {
			return errPayload
		}
		s.log.Error("dispatch work quarantined", "event_id", id)
		return nil
	}
	return s.match(ctx, w)
}
