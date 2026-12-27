package riders

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type Point struct{ Lat, Lng float64 }

func (p Point) Valid() bool {
	return p.Lat >= -85.05112878 && p.Lat <= 85.05112878 && p.Lng >= -180 && p.Lng <= 180
}

type Ping struct {
	Rider uuid.UUID
	Point
}

type Presence struct {
	Pairing   bool // Advisory dispatch filter. SQL reservation rechecks occupancy.
	DB        *pgxpool.Pool
	RadiusKM  float64
	Metrics   *Metrics
	Redis     *redis.Client
	Namespace string
}

const record = `
-- Script errors do not roll back preceding writes. Check seen before GEOADD.
local kind = redis.call('TYPE', KEYS[2]).ok
if kind ~= 'none' and kind ~= 'zset' then return redis.error_reply('invalid heartbeat store') end
local t = redis.call('TIME')
redis.call('GEOADD', KEYS[1], ARGV[1], ARGV[2], ARGV[3])
return redis.call('ZADD', KEYS[2], t[1]*1000 + math.floor(t[2]/1000), ARGV[3])
`

// Record pipelines independent atomic pings. Server time determines freshness.
func (p Presence) Record(ctx context.Context, pings []Ping) error {
	if len(pings) == 0 {
		return nil
	}
	keys := []string{p.Namespace + ":geo", p.Namespace + ":seen"}
	for _, ping := range pings {
		if !ping.Valid() || ping.Rider == uuid.Nil {
			p.Invalid()
			return errors.New("invalid ping")
		}
	}
	start := time.Now()
	_, err := p.Redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, ping := range pings {
			pipe.Eval(ctx, record, keys, ping.Lng, ping.Lat, ping.Rider.String())
		}
		return nil
	})
	p.observeRedis(start, err)
	if err == nil && p.Metrics != nil {
		p.Metrics.Pings.Add(int64(len(pings)))
	}
	return err
}

// Discard is scoped to the new, unpublished fixture IDs.
func (p Presence) Discard(ctx context.Context, pings []Ping) error {
	if len(pings) == 0 {
		return nil
	}
	ids := make([]any, len(pings))
	for i, ping := range pings {
		ids[i] = ping.Rider.String()
	}
	_, err := p.Redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.ZRem(ctx, p.Namespace+":geo", ids...)
		pipe.ZRem(ctx, p.Namespace+":seen", ids...)
		return nil
	})
	return err
}

// DistanceKM uses the same spherical radius as Redis GEO.
func DistanceKM(a, b Point) float64 {
	const rad = math.Pi / 180
	x, y := math.Sin((a.Lat-b.Lat)*rad/2), math.Sin((a.Lng-b.Lng)*rad/2)
	return 2 * 6372.797560856 * math.Asin(math.Sqrt(min(1, x*x+math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*y*y)))
}
