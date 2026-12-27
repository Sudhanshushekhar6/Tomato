package riders

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

type Candidate struct {
	Rider      uuid.UUID
	DistanceKM float64
}

// Nearby ranks advisory candidates only. The future worker must refresh
// presence and recheck eligibility under the order and rider locks.
func (p Presence) Nearby(ctx context.Context, pickup Point, order uuid.UUID, round, limit int) ([]Candidate, error) {
	start := time.Now()
	defer func() {
		if m := p.Metrics; m != nil {
			m.Searches.Add(1)
			m.SearchMicros.Add(time.Since(start).Microseconds())
		}
	}()
	if !pickup.Valid() || !(p.RadiusKM > 0) || math.IsInf(p.RadiusKM, 0) || limit <= 0 || round <= 0 || order == uuid.Nil {
		return nil, errors.New("invalid candidate search")
	}
	// Rebuild each prefix from one ranking. Extend through the entire last
	// distance tie, even if Redis returned enough candidates in arbitrary tie order.
	for count := 32; ; count *= 2 {
		tick := time.Now()
		hits, err := p.Redis.GeoSearchLocation(ctx, p.Namespace+":geo", &redis.GeoSearchLocationQuery{
			GeoSearchQuery: redis.GeoSearchQuery{Longitude: pickup.Lng, Latitude: pickup.Lat, Radius: p.RadiusKM, RadiusUnit: "km", Sort: "ASC", Count: count},
			WithDist:       true, WithCoord: true,
		}).Result()
		p.observeRedis(tick, err)
		if err != nil {
			return nil, err
		}
		if len(hits) == 0 {
			return []Candidate{}, nil
		}
		slices.SortFunc(hits, func(a, b redis.GeoLocation) int {
			if d := cmp.Compare(a.Dist, b.Dist); d != 0 {
				return d
			}
			return cmp.Compare(a.Name, b.Name)
		})
		ids := make([]uuid.UUID, 0, len(hits))
		for _, h := range hits {
			id, err := uuid.Parse(h.Name)
			if err != nil || id.String() != h.Name {
				return nil, errors.New("invalid geo member")
			}
			ids = append(ids, id)
		}
		free, err := p.available(ctx, ids, order, round)
		if err != nil {
			return nil, err
		}
		fresh, err := p.Latest(ctx, free)
		if err != nil {
			return nil, err
		}
		out := make([]Candidate, 0, min(len(free), limit))
		for i, id := range ids {
			sample, ok := fresh[id]
			h := hits[i]
			// If a rider moved between GEOSEARCH and Latest, defer them to a new ranking.
			if ok && sample.Current() && h.Longitude == sample.Lng && h.Latitude == sample.Lat {
				out = append(out, Candidate{Rider: id, DistanceKM: h.Dist})
				if len(out) == limit {
					break
				}
			}
		}
		if len(hits) < count || (len(out) == limit && out[limit-1].DistanceKM < hits[len(hits)-1].Dist) {
			return out, nil
		}
	}
}

func (p Presence) available(ctx context.Context, ids []uuid.UUID, order uuid.UUID, round int) ([]uuid.UUID, error) {
	rows, err := p.DB.Query(ctx, `SELECT r.actor_id FROM riders r JOIN actors a ON r.actor_id=a.id
 WHERE a.enabled AND r.actor_id=ANY($1::uuid[])
 AND NOT EXISTS(SELECT FROM offers WHERE order_id=$2 AND search_round=$3 AND rider_id=r.actor_id)
 AND (NOT $4::boolean OR r.actor_id NOT IN (
 SELECT h.rider_id FROM offers h JOIN orders paired ON paired.id=h.order_id
 LEFT JOIN route_stops rs ON rs.order_id=h.order_id
 WHERE h.state IN ('PENDING','ASSIGNED') AND h.rider_id=ANY($1::uuid[])
 GROUP BY h.rider_id HAVING count(*)>1 OR bool_or(h.state='PENDING' OR paired.status<>'READY' OR rs.order_id IS NOT NULL)))
 AND EXISTS(SELECT FROM rider_slots s WHERE s.rider_id=r.actor_id
   AND NOT EXISTS(SELECT FROM offers o WHERE o.rider_id=s.rider_id AND o.slot_no=s.slot_no
     AND o.state IN ('PENDING','ASSIGNED')))`, ids, order, round, p.Pairing)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}
