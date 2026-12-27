package riders

import (
	"context"
	"log/slog"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const Silence = 60 * time.Second

type Metrics struct {
	Pings, Invalid, Missing, Offline, Removed atomic.Int64
	RedisCalls, RedisFailures, RedisMicros    atomic.Int64
	Searches, SearchMicros                    atomic.Int64
}

func (p Presence) Invalid() {
	if p.Metrics != nil {
		p.Metrics.Invalid.Add(1)
	}
}

func (p Presence) observeRedis(start time.Time, err error) {
	if m := p.Metrics; m != nil {
		m.RedisCalls.Add(1)
		m.RedisMicros.Add(time.Since(start).Microseconds())
		if err != nil {
			m.RedisFailures.Add(1)
		}
	}
}

// Locations provides replaceable observations for tracking. A missing ID
// indicates offline or unknown. A dependency error invalidates the batch.
type Locations interface {
	Latest(context.Context, []uuid.UUID) (map[uuid.UUID]Observation, error)
}

type Observation struct {
	Point
	ObservedAt       time.Time
	expires, refresh time.Time
}

// Current is for display. Reservation decisions must refresh before locking
// and check Usable after waiting for the locks.
func (o Observation) Current() bool { return time.Now().Before(o.expires) }
func (o Observation) Usable() bool  { return time.Now().Before(o.refresh) }

func remaining(now, seen int64) time.Duration {
	if seen <= 0 || seen > now || now-seen >= Silence.Milliseconds() {
		return 0
	}
	return Silence - time.Duration(now-seen)*time.Millisecond
}

func (p Presence) Latest(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Observation, error) {
	out := make(map[uuid.UUID]Observation, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = id.String()
	}
	// MULTI/EXEC pairs coordinates with the matching heartbeat and Redis clock.
	var clock *redis.TimeCmd
	var geo *redis.GeoPosCmd
	var seen *redis.FloatSliceCmd
	start := time.Now()
	_, err := p.Redis.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		clock = pipe.Time(ctx)
		geo = pipe.GeoPos(ctx, p.Namespace+":geo", names...)
		seen = pipe.ZMScore(ctx, p.Namespace+":seen", names...)
		return nil
	})
	p.observeRedis(start, err)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		pos, stamp := geo.Val()[i], int64(seen.Val()[i])
		if pos == nil || stamp <= 0 {
			if p.Metrics != nil {
				p.Metrics.Missing.Add(1)
			}
			continue
		}
		ttl := remaining(clock.Val().UnixMilli(), stamp)
		sample := Observation{Point: Point{Lat: pos.Latitude, Lng: pos.Longitude}, ObservedAt: time.UnixMilli(stamp).UTC(),
			expires: start.Add(ttl), refresh: start.Add(min(ttl, time.Second))}
		if !sample.Current() {
			if p.Metrics != nil {
				p.Metrics.Offline.Add(1)
			}
			continue
		}
		out[id] = sample
	}
	return out, nil
}

const sweep = `
local t=redis.call('TIME')
local cutoff=t[1]*1000+math.floor(t[2]/1000)-ARGV[1]
local ids=redis.call('ZRANGEBYSCORE',KEYS[2],'-inf',cutoff,'LIMIT',0,256)
if #ids>0 then
 redis.call('ZREM',KEYS[1],unpack(ids))
 redis.call('ZREM',KEYS[2],unpack(ids))
end
return #ids
`

func (p Presence) Sweep(ctx context.Context) (int64, error) {
	start := time.Now()
	n, err := p.Redis.Eval(ctx, sweep, []string{p.Namespace + ":geo", p.Namespace + ":seen"}, Silence.Milliseconds()).Int64()
	p.observeRedis(start, err)
	if err == nil && p.Metrics != nil {
		p.Metrics.Removed.Add(n)
	}
	return n, err
}

func (p Presence) Run(ctx context.Context, log *slog.Logger) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := p.Sweep(ctx); err != nil && ctx.Err() == nil {
				log.Warn("presence cleanup failed", "dependency", "redis")
			}
			if m := p.Metrics; m != nil {
				if p.DB != nil {
					stat := p.DB.Stat()
					var mem runtime.MemStats
					runtime.ReadMemStats(&mem)
					log.Info("runtime sample", "goroutines", runtime.NumGoroutine(), "heap_bytes", mem.HeapAlloc, "pool_busy", stat.AcquiredConns(), "pool_size", stat.TotalConns(), "pool_max", stat.MaxConns(), "pool_waits", stat.EmptyAcquireCount(), "wait_ms", stat.EmptyAcquireWaitTime().Milliseconds())
				}
				log.Info("rider presence totals", "pings", m.Pings.Load(), "invalid", m.Invalid.Load(),
					"missing", m.Missing.Load(), "offline_reads", m.Offline.Load(), "offline_removed", m.Removed.Load(),
					"redis_calls", m.RedisCalls.Load(), "redis_errors", m.RedisFailures.Load(), "redis_us", m.RedisMicros.Load(),
					"searches", m.Searches.Load(), "search_us", m.SearchMicros.Load())
			}
		}
	}
}
