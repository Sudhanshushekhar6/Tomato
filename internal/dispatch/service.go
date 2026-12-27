package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const group = "dispatchers"
const workers = 3

type counters struct {
	Offers, Assigned, Expired, Retries, Conflicts, PublishErrors, Reclaimed, Repairs, Failed atomic.Int64
}

type Service struct {
	db       *pgxpool.Pool
	client   *redis.Client
	presence riders.Presence
	stream   string
	log      *slog.Logger
	metrics  counters
	batching bool
	speed    float64
	surge    *pressure
	beats    [workers + 5]atomic.Int64
}

func New(p riders.Presence, stream string, log *slog.Logger) *Service {
	return &Service{db: p.DB, client: p.Redis, presence: p, speed: 20, stream: stream, log: log}
}

// ConfigureRouting runs once before the service is shared with HTTP or workers.
func (s *Service) ConfigureRouting(batch, surge bool, speed float64) {
	s.batching = batch
	s.presence.Pairing = batch
	s.speed = speed
	if surge {
		s.surge = &pressure{}
	}
}

func (s *Service) Healthy() bool {
	for i := range s.beats {
		if time.Since(time.UnixMilli(s.beats[i].Load())) > 25*time.Second {
			return false
		}
	}
	return true
}

func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	start := func(idx int, name string, interval time.Duration, fn func(context.Context) error) {
		wg.Go(func() {
			defer s.beats[idx].Store(0)
			for ctx.Err() == nil {
				s.beats[idx].Store(time.Now().UnixMilli())
				task, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := fn(task)
				cancel()
				wait := interval
				if err != nil && ctx.Err() == nil {
					s.log.Warn("dispatch loop retry", "operation", name)
					wait = max(wait, 500*time.Millisecond)
				}
				if wait > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					}
				}
			}
		})
	}
	start(0, "relay", 250*time.Millisecond, s.relay)
	start(1, "expire", 500*time.Millisecond, s.expire)
	start(2, "reconcile", 10*time.Second, s.reconcile)
	start(3, "monitor", 10*time.Second, s.monitor)
	if s.surge != nil {
		wg.Go(func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for ctx.Err() == nil {
				probe, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := s.samplePressure(probe)
				cancel()
				if err != nil {
					s.surge.reset()
					s.log.Warn("surge sample unavailable")
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}
	cursor, owner := "0-0", uuid.NewString()
	start(4, "reclaim", time.Second, func(ctx context.Context) error {
		next, err := s.reclaim(ctx, owner, cursor)
		if next != "" {
			cursor = next
		}
		return err
	})
	for i := range workers {
		consumer := uuid.NewString()
		start(i+5, "consume", 0, func(ctx context.Context) error { return s.read(ctx, consumer) })
	}
	wg.Wait()
}

func (s *Service) ensureGroup(ctx context.Context) error {
	err := s.client.XGroupCreateMkStream(ctx, s.stream, group, "0").Err()
	if err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return nil
	}
	return err
}

func (s *Service) read(ctx context.Context, consumer string) error {
	streams, err := s.client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: group, Consumer: consumer, Streams: []string{s.stream, ">"}, Count: 1, Block: 500 * time.Millisecond,
	}).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "NOGROUP") {
			return s.ensureGroup(ctx)
		}
		return err
	}
	for _, stream := range streams {
		for _, m := range stream.Messages {
			if err := s.handle(ctx, m); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) reclaim(ctx context.Context, consumer, cursor string) (string, error) {
	entries, next, err := s.client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream: s.stream, Group: group, Consumer: consumer, MinIdle: 30 * time.Second, Start: cursor, Count: 16,
	}).Result()
	if err != nil {
		if strings.HasPrefix(err.Error(), "NOGROUP") {
			return "0-0", s.ensureGroup(ctx)
		}
		return cursor, err
	}
	var last error
	for _, m := range entries {
		s.metrics.Reclaimed.Add(1)
		if err := s.handle(ctx, m); err != nil {
			last = err
		}
	}
	return next, last
}

func (s *Service) handle(ctx context.Context, m redis.XMessage) error {
	start := time.Now()
	err := s.process(ctx, m)
	if err == nil {
		err = s.client.XAck(ctx, s.stream, group, m.ID).Err()
	}
	if err != nil {
		s.metrics.Failed.Add(1)
	}
	s.log.Info("dispatch processing", "stream_id", m.ID, "duration_us", time.Since(start).Microseconds(), "retry", err != nil)
	return err
}

// Read group state and trim in one Redis operation, so a concurrent
// delivery or group recreation cannot invalidate the trimming boundary.
const trim = `
local groups=redis.call('XINFO','GROUPS',KEYS[1])
if #groups~=1 then return 0 end
local info={}
for i=1,#groups[1],2 do info[groups[1][i]]=groups[1][i+1] end
if info.name~=ARGV[1] then return 0 end
local pending=redis.call('XPENDING',KEYS[1],ARGV[1])
local boundary=info['last-delivered-id']
if pending[1]>0 then boundary=pending[2] end
return redis.call('XTRIM',KEYS[1],'MINID','~',boundary,'LIMIT',1000)
`

func (s *Service) monitor(ctx context.Context) error {
	var outstanding, waiting, dead, lag int64
	err := s.db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE dead_at IS NULL),count(*) FILTER(WHERE dead_at IS NOT NULL),
 coalesce(greatest(0,extract(epoch FROM statement_timestamp()-min(due_at) FILTER(WHERE dead_at IS NULL))*1000),0)::bigint,
 (SELECT count(*) FROM orders WHERE status='READY' AND empty_searches>0)
 FROM outbox b JOIN orders o ON o.id=b.order_id AND o.dispatch_generation=b.generation
 WHERE b.consumed_at IS NULL AND o.status='READY'`).Scan(&outstanding, &dead, &lag, &waiting)
	if err != nil {
		return err
	}
	groups, err := s.client.XInfoGroups(ctx, s.stream).Result()
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.Name != group {
			continue
		}
		m := &s.metrics
		level := slog.LevelInfo
		if dead > 0 || lag > 30000 {
			level = slog.LevelWarn
		}
		s.log.Log(ctx, level, "dispatch totals", "queue_lag", g.Lag, "pending", g.Pending, "outstanding", outstanding,
			"oldest_due_ms", lag, "quarantined", dead, "waiting", waiting, "offers", m.Offers.Load(), "assigned", m.Assigned.Load(),
			"expired", m.Expired.Load(), "search_retries", m.Retries.Load(), "conflicts", m.Conflicts.Load(),
			"publish_errors", m.PublishErrors.Load(), "reclaimed", m.Reclaimed.Load(), "repairs", m.Repairs.Load(), "worker_errors", m.Failed.Load())
	}
	return s.client.Eval(ctx, trim, []string{s.stream}, group).Err()
}
