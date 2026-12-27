package dispatch

import (
	"context"
	"errors"

	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Discovery is advisory. Never add another order lock after locking a rider.
func lockPair(ctx context.Context, tx pgx.Tx, id uuid.UUID, peer *uuid.UUID) error {
	if peer == nil {
		return nil
	}
	return platform.LockRows(ctx, tx, platform.Locks{Orders: []uuid.UUID{id, *peer}})
}

func discover(ctx context.Context, tx pgx.Tx, rider, id uuid.UUID) (*uuid.UUID, error) {
	var peer uuid.UUID
	err := tx.QueryRow(ctx, `SELECT order_id FROM offers WHERE rider_id=$1
 AND state IN ('PENDING','ASSIGNED') ORDER BY slot_no LIMIT 1`, rider).Scan(&peer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &peer, lockPair(ctx, tx, id, &peer)
}

type pair struct{ first, second uuid.UUID }

// Compare pickup -> A -> B with pickup -> B -> A. The second stop
// incurs the entire detour. A 60 degree cone and 2 km bound prevent
// pairing opposite trips or distant endpoints, even at high speeds.
func plan(pickup, a, b riders.Point, speed float64) (reverse, ok bool) {
	da, db, between := riders.DistanceKM(pickup, a), riders.DistanceKM(pickup, b), riders.DistanceKM(a, b)
	if speed <= 0 || between > 2 || between*between > da*da+db*db-da*db+1e-9 {
		return false, false
	}
	extra := min(da+between, db+between) - max(da, db)
	return db < da, extra*1.3*60/speed <= 5
}

// Both order locks and the rider lock are held. Ignore only this proposal
// on acceptance. A changed partner, pending first hold or third stop fails.
func (s *Service) planPair(ctx context.Context, tx pgx.Tx, rider, id uuid.UUID, peer *uuid.UUID) (pair, error) {
	var prev uuid.UUID
	var pickup, a, b riders.Point
	err := tx.QueryRow(ctx, `SELECT old.id,o.pickup_lat,o.pickup_lng,old.drop_lat,old.drop_lng,o.drop_lat,o.drop_lng
 FROM offers f JOIN orders old ON old.id=f.order_id JOIN orders o ON o.id=$2
 WHERE f.rider_id=$1 AND f.state='ASSIGNED' AND old.id=$3
 AND o.status='READY' AND old.status='READY' AND old.restaurant_id=o.restaurant_id
 AND (old.pickup_lat,old.pickup_lng)=(o.pickup_lat,o.pickup_lng)
 AND NOT EXISTS(SELECT FROM route_stops WHERE order_id IN (old.id,o.id))
 AND NOT EXISTS(SELECT FROM offers x WHERE x.rider_id=$1 AND x.state IN ('ASSIGNED','PENDING')
 AND x.order_id NOT IN (old.id,o.id))`, rider, id, peer).Scan(&prev, &pickup.Lat, &pickup.Lng, &a.Lat, &a.Lng, &b.Lat, &b.Lng)
	if errors.Is(err, pgx.ErrNoRows) {
		return pair{}, errBusy
	}
	if err != nil {
		return pair{}, err
	}
	reverse, ok := plan(pickup, a, b, s.speed)
	if !ok {
		return pair{}, errBusy
	}
	if reverse {
		return pair{id, prev}, nil
	}
	return pair{prev, id}, nil
}

func (p pair) save(ctx context.Context, tx pgx.Tx, rider uuid.UUID) error {
	_, err := tx.Exec(ctx, `WITH route AS (INSERT INTO routes(rider_id) VALUES ($1) RETURNING id)
 INSERT INTO route_stops(route_id,position,order_id)
 SELECT id,1,$2::uuid FROM route UNION ALL SELECT id,2,$3::uuid FROM route`, rider, p.first, p.second)
	return err
}
