// Package tracking combines versioned orders and ephemeral rider observations.
package tracking

import (
	"context"
	"math"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Reader struct {
	DB        *pgxpool.Pool
	Locations riders.Locations
	SpeedKMH  float64
}

type scope struct {
	order, owner uuid.UUID
	tokenVersion int
}

type Event struct {
	ID       uuid.UUID `json:"id"`
	Status   string    `json:"status"`
	Total    int64     `json:"total"`
	Kind     string    `json:"kind"`
	Version  int64     `json:"-"`
	Occurred time.Time `json:"-"`
}

type Position struct {
	Lat        float64   `json:"lat"`
	Lng        float64   `json:"lng"`
	ObservedAt time.Time `json:"observed_at"`
	Fresh      bool      `json:"fresh"`
}

type Update struct {
	Rider  *Position  `json:"rider"`
	ETA    *time.Time `json:"eta"`
	Reason string     `json:"eta_reason"`
}

type Snapshot struct {
	Event
	Update
	Assigned     bool `json:"assigned"`
	pickup, drop riders.Point
	via          riders.Point
	second       bool
	riderID      uuid.UUID
	delivered    *time.Time
	sample       riders.Observation
	readAt       time.Time
}

func (s Snapshot) Terminal() bool { return s.Status == "DELIVERED" || s.Status == "CANCELLED" }

func (s *Snapshot) estimate(now time.Time, speed float64, unavailable bool) {
	s.Update = Update{}
	switch {
	case s.Status == "DELIVERED":
		s.Reason = "DELIVERED"
		if s.delivered != nil {
			actual := s.delivered.UTC()
			s.ETA = &actual
		}
	case s.Status == "CANCELLED":
		s.Reason = "CANCELLED"
	case !s.Assigned:
		s.Reason = "UNASSIGNED"
	case unavailable:
		s.Reason = "UNAVAILABLE"
	case !s.sample.Current():
		s.Reason = "RIDER_OFFLINE"
	default:
		s.Rider = &Position{s.sample.Lat, s.sample.Lng, s.sample.ObservedAt, true}
		s.Reason = "ESTIMATED"
		var via []riders.Point
		if s.second {
			via = []riders.Point{s.via}
		}
		eta := arrival(now, s.sample.Point, s.pickup, s.drop, s.Status == "PICKED_UP", speed, via...)
		s.ETA = &eta
	}
}

func arrival(now time.Time, from, pickup, drop riders.Point, pickedUp bool, speed float64, via ...riders.Point) time.Time {
	var km float64
	var wait time.Duration
	if !pickedUp {
		km = riders.DistanceKM(from, pickup)
		from = pickup
		wait = 2 * time.Minute
	}
	for _, stop := range via {
		km += riders.DistanceKM(from, stop)
		from = stop
	}
	km += riders.DistanceKM(from, drop)
	return now.UTC().Add(wait + time.Duration(math.Ceil(km*1.3*60/speed))*time.Minute)
}

func (r Reader) Read(ctx context.Context, p auth.Principal, id uuid.UUID) (Snapshot, error) {
	if err := p.Require(auth.Customer); err != nil {
		return Snapshot{}, err
	}
	k := scope{id, p.ID, p.Version}
	batch, err := r.batch(ctx, []scope{k})
	if err != nil {
		return Snapshot{}, err
	}
	if !time.Now().Before(p.ExpiresAt) {
		return Snapshot{}, auth.ErrUnauthorized
	}
	s, ok := batch[k]
	if !ok {
		return Snapshot{}, auth.ErrNotFound
	}
	return s, nil
}

const scopedOrders = `
 FROM unnest($1::uuid[], $2::uuid[], $3::int[]) k(id,owner,ver)
 JOIN orders o ON o.id=k.id AND o.customer_id=k.owner
 JOIN actors a ON a.id=k.owner AND a.enabled AND a.token_version=k.ver
 LEFT JOIN offers f ON f.order_id=o.id AND f.state='ASSIGNED'`

// Discover authorized riders before consulting Redis. The final statement is
// the authoritative snapshot. Only attach a sample if the same assignment
// brackets the Redis read. A newly assigned order gets one bounded retry.
func (r Reader) batch(ctx context.Context, keys []scope) (map[scope]Snapshot, error) {
	ids, owners, versions := make([]uuid.UUID, len(keys)), make([]uuid.UUID, len(keys)), make([]int32, len(keys))
	for i, k := range keys {
		ids[i], owners[i], versions[i] = k.order, k.owner, int32(k.tokenVersion)
	}
	args := []any{ids, owners, versions}
	rows, err := r.DB.Query(ctx, "SELECT o.id,f.rider_id"+scopedOrders+" WHERE f.rider_id IS NOT NULL", args...)
	if err != nil {
		return nil, err
	}
	assignments := make(map[uuid.UUID]uuid.UUID)
	for rows.Next() {
		var order, rider uuid.UUID
		if err = rows.Scan(&order, &rider); err != nil {
			rows.Close()
			return nil, err
		}
		assignments[order] = rider
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	result := make(map[scope]Snapshot, len(keys))
	for attempt := 0; attempt < 2; attempt++ {
		clear(result)
		seen := map[uuid.UUID]bool{}
		var unique []uuid.UUID
		for _, id := range assignments {
			if !seen[id] {
				seen[id] = true
				unique = append(unique, id)
			}
		}
		locations, redisErr := r.Locations.Latest(ctx, unique)
		readAt := time.Now()
		rows, err = r.DB.Query(ctx, `SELECT o.id,k.owner,k.ver,o.status,o.total,o.version,e.kind,e.occurred_at,
      o.pickup_lat,o.pickup_lng,o.drop_lat,o.drop_lng,o.delivered_at,coalesce(f.rider_id,'00000000-0000-0000-0000-000000000000'),
 prior.id IS NOT NULL,coalesce(prior.drop_lat,0),coalesce(prior.drop_lng,0)
 `+scopedOrders+` JOIN order_events e ON e.order_id=o.id AND e.version=o.version
 LEFT JOIN route_stops dst ON dst.order_id=o.id AND dst.position=2 AND dst.released_at IS NULL
 LEFT JOIN route_stops src ON src.route_id=dst.route_id AND src.position=1 AND src.released_at IS NULL
 LEFT JOIN orders prior ON prior.id=src.order_id`, args...)
		if err != nil {
			return nil, err
		}
		retry := false
		for rows.Next() {
			var k scope
			s := Snapshot{readAt: readAt}
			if err = rows.Scan(&s.ID, &k.owner, &k.tokenVersion, &s.Status, &s.Total, &s.Version, &s.Kind, &s.Occurred,
				&s.pickup.Lat, &s.pickup.Lng, &s.drop.Lat, &s.drop.Lng, &s.delivered, &s.riderID, &s.second, &s.via.Lat, &s.via.Lng); err != nil {
				rows.Close()
				return nil, err
			}
			k.order = s.ID
			s.Assigned = s.riderID != uuid.Nil
			changed := s.Assigned && assignments[s.ID] != s.riderID
			if changed {
				assignments[s.ID] = s.riderID
				retry = true
			} else {
				s.sample = locations[s.riderID]
			}
			s.estimate(readAt, r.SpeedKMH, redisErr != nil || changed)
			result[k] = s
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if !retry {
			break
		}
	}
	return result, nil
}

// History pages never hold a pool connection across a client write.
func (r Reader) history(ctx context.Context, k scope, after, through int64) ([]Event, error) {
	rows, err := r.DB.Query(ctx, `SELECT e.order_id,e.version,e.status,e.kind,e.occurred_at,o.total
 FROM order_events e JOIN orders o ON o.id=e.order_id JOIN actors a ON a.id=o.customer_id
 WHERE o.id=$1 AND a.id=$2 AND a.enabled AND a.token_version=$3 AND e.version>$4 AND e.version<=$5
 AND EXISTS(SELECT FROM order_events WHERE order_id=o.id AND version=$4)
 ORDER BY e.version LIMIT 64`, k.order, k.owner, k.tokenVersion, after, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.Version, &e.Status, &e.Kind, &e.Occurred, &e.Total); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
