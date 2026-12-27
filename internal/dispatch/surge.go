package dispatch

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Local, advisory samples only. Matching still checks distance, heartbeat
// and the authoritative SQL slot on every attempt.
type pressure struct {
	mu            sync.Mutex
	at            time.Time
	high, active  map[int]bool
	priorityPages int
}

const pickupZone = `floor((o.pickup_lat+90)*20)::int*10000+floor((o.pickup_lng+180)*20)::int`

func zone(p riders.Point) int {
	return int(math.Floor((p.Lat+90)*20))*10000 + int(math.Floor((p.Lng+180)*20))
}

func (p *pressure) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.at = time.Time{}
	p.high = nil
	p.active = nil
	p.priorityPages = 0
}

func (p *pressure) record(now time.Time, demand, slots map[int]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	high, active := map[int]bool{}, map[int]bool{}
	for z, n := range demand {
		// Any positive backlog with zero free slots is above threshold.
		if n > 2*slots[z] {
			high[z] = true
			if p.high[z] && now.Sub(p.at) < 20*time.Second {
				active[z] = true
			}
		}
	}
	p.high, p.active, p.at = high, active, now
}

func (p *pressure) hot(location riders.Point) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.at) < 20*time.Second && p.active[zone(location)]
}

// At least every third claim uses the ordinary oldest-due ordering.
func (p *pressure) priority() []int {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.at) >= 20*time.Second || len(p.active) == 0 || p.priorityPages >= 2 {
		p.priorityPages = 0
		return nil
	}
	p.priorityPages++
	zones := make([]int, 0, len(p.active))
	for z := range p.active {
		zones = append(zones, z)
	}
	return zones
}

func (s *Service) samplePressure(ctx context.Context) error {
	started := time.Now()
	rows, err := s.db.Query(ctx, `SELECT `+pickupZone+`,count(*) FROM orders o
 WHERE o.status='READY' AND NOT EXISTS(SELECT FROM offers WHERE order_id=o.id AND state='ASSIGNED')
 GROUP BY 1 LIMIT 10001`)
	if err != nil {
		return err
	}
	demand, free := map[int]int{}, map[int]int{}
	for rows.Next() {
		var z, n int
		if err := rows.Scan(&z, &n); err != nil {
			rows.Close()
			return err
		}
		demand[z] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(demand) == 0 {
		s.surge.reset()
		return nil
	}
	// Release the DB connection before pipelined presence reads. Discard
	// oversized or incomplete samples instead of inferring missing supply.
	rows, err = s.db.Query(ctx, `SELECT s.rider_id,count(*) FROM rider_slots s JOIN actors a ON a.id=s.rider_id
 WHERE a.enabled AND NOT EXISTS(SELECT FROM offers h WHERE h.rider_id=s.rider_id
 AND h.slot_no=s.slot_no AND state IN ('PENDING','ASSIGNED')) GROUP BY s.rider_id LIMIT 10001`)
	if err != nil {
		return err
	}
	type supply struct {
		ID    uuid.UUID
		Slots int
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[supply])
	if err != nil {
		return err
	}
	if len(demand) > 10000 || len(all) > 10000 {
		return errors.New("surge sample too large")
	}
	for len(all) > 0 {
		page := all[:min(len(all), 256)]
		all = all[len(page):]
		ids := make([]uuid.UUID, len(page))
		for i, r := range page {
			ids[i] = r.ID
		}
		samples, err := s.presence.Latest(ctx, ids)
		if err != nil {
			return err
		}
		for _, r := range page {
			if v, ok := samples[r.ID]; ok && v.Current() {
				free[zone(v.Point)] += r.Slots
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.surge.record(started, demand, free)
	return nil
}
