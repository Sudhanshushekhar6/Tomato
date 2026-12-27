//go:build integration && dispatchload

package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/google/uuid"
)

// Early P4 exercise of real Gin handlers, two independent consumer pools
// and both stores. Sample every tenth checkout over a real local SSE connection.
func TestDispatchLoad(t *testing.T) {
	for _, tc := range []struct {
		name     string
		n        int
		interval time.Duration
	}{
		{"paced300", 300, 400 * time.Millisecond}, {"moving200", 200, 50 * time.Millisecond}, {"burst300", 300, 0},
	} {
		t.Run(tc.name, func(t *testing.T) { runProfile(t, tc.n, tc.interval) })
	}
}

func runProfile(t *testing.T, n int, interval time.Duration) {
	svc, _, _ := fixtures(t)
	log := slog.New(slog.DiscardHandler)
	s := &shop{Service: svc}
	s.r = New(log, nil, svc, Services{DB: svc.DB, Tokens: svc.Tokens, Presence: svc.Presence,
		Dispatch: dispatch.New(svc.Presence, svc.Presence.Namespace+":match", log), WebhookSecret: []byte(os.Getenv("PAYMENT_WEBHOOK_SECRET"))})
	w := post(s.r, `{"riders":100,"customers":10,"restaurants":1,"near":{"lat":12.97,"lng":77.59},"rider_capacity":2}`, "application/json")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &s.Response) != nil || len(s.Riders) != 100 {
		t.Fatal("fixture failure")
	}
	s.workers(t)
	url, h := replica(t, s)
	var tracked atomic.Int64
	var streams sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	var failures, delivered, pings atomic.Int64
	var first sync.Once
	fail := func(stage string, code int) {
		failures.Add(1)
		first.Do(func() { t.Errorf("first failure at %s HTTP %d", stage, code) })
	}
	body := fmt.Sprintf(`{"restaurant_id":"%s","total":100,"dropoff":{"lat":12.99,"lng":77.60}}`, s.Restaurants[0].ID)
	poll := func(r eval.Actor) {
		w := s.call(pollPath(r), r.Token, "", "")
		var result struct {
			Offers []dispatch.Offer `json:"offers"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			fail("poll", w.Code)
			return
		}
		for _, f := range result.Offers {
			w := s.call(acceptPath(r, f.ID.String()), r.Token, "", "")
			var o orders.Order
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &o) != nil || o.ID != f.Order || o.Status != "READY" {
				fail("assign", w.Code)
				continue
			}
			if w = s.change(f.Order.String(), r.Token, pickup); w.Code != 200 {
				fail("pickup", w.Code)
				continue
			}
			if w = s.change(f.Order.String(), r.Token, deliver); w.Code != 200 {
				fail("delivery", w.Code)
				continue
			}
			delivered.Add(1)
		}
	}
	var startDB time.Time
	if err := s.DB.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&startDB); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i, r := range s.Riders {
		wg.Go(func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(i) * 5 * time.Millisecond):
			}
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for tick := 0; ; tick++ {
				if tick%10 == i%10 {
					b := fmt.Sprintf(`{"lat":%.6f,"lng":77.59}`, 12.97+float64((i+tick/10)%100)*.00002)
					if w := s.call(location(r.ID), r.Token, b, ""); w.Code != 204 {
						fail("ping", w.Code)
					} else {
						pings.Add(1)
					}
				}
				poll(r)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}
	// Open-loop arrival schedule. Bound the checkout fan-out during the
	// synchronized burst so HTTP still has room for polling and delivery.
	slots := make(chan struct{}, 10)
	for i := range n {
		wg.Go(func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(start.Add(time.Duration(i) * interval))):
			}
			select {
			case <-ctx.Done():
				return
			case slots <- struct{}{}:
			}
			defer func() { <-slots }()
			w := s.call(createPath, s.Customers[i%10].Token, body, uuid.NewString())
			var o orders.Order
			if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &o) != nil {
				fail("place", w.Code)
				return
			}
			id := o.ID.String()
			if i%10 == 0 {
				streamCtx, stop := context.WithTimeout(ctx, 20*time.Second)
				f, err := openFeed(streamCtx, url, id, s.Customers[i%10].Token, "")
				if err != nil {
					stop()
					fail("connect", 0)
					return
				}
				streams.Go(func() {
					defer stop()
					defer f.Close()
					version := 0
					for {
						name, v, snap, err := f.next()
						if err != nil {
							fail("tracking closed early", 0)
							return
						}
						if name == "location" {
							continue
						}
						if v != version+1 || snap.ID != o.ID || (version == 0) != (name == "snapshot") {
							fail("tracking gap", v)
							return
						}
						version = v
						if snap.Status == "DELIVERED" {
							tracked.Add(1)
							return
						}
					}
				})
			}
			if w = s.pay(payment(id, id)); w.Code != 200 {
				fail("pay", w.Code)
				return
			}
			for _, cmd := range []string{acceptOrder, readyOrder} {
				if w = s.change(id, s.Restaurants[0].Token, cmd); w.Code != 200 {
					fail("status", w.Code)
					return
				}
			}
		})
	}
	window := time.Duration(n) * interval
	deadline := start.Add(window + 60*time.Second)
	nextAudit := start
	for time.Now().Before(deadline) {
		if time.Now().After(nextAudit) {
			s.audit(t)
			nextAudit = time.Now().Add(3 * time.Second)
		}
		if failures.Load() > 0 || int(delivered.Load()) == n && int(tracked.Load()) == n/10 && time.Since(start) >= window {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	streams.Wait()
	t.Logf("TRACK completed=%d timed_events=%d mean_lag_ms=%.2f slow=%d", tracked.Load(), h.Metrics.Events.Load(), float64(h.Metrics.LatencyMS.Load())/float64(max(1, h.Metrics.Events.Load())), h.Metrics.Slow.Load())
	elapsed := time.Since(start)
	s.audit(t)
	if window == 0 {
		window = elapsed
	}
	var created, inWindow, done, all, active, outstanding int
	var offerMS, acceptMS []float64
	err := s.DB.QueryRow(t.Context(), `WITH stats AS (
 SELECT o.id,o.created_at,o.delivered_at,e.occurred_at AS ready,min(f.issued_at) AS issued,min(f.accepted_at) AS accepted
 FROM orders o JOIN order_events e ON e.order_id=o.id AND e.kind='READY' LEFT JOIN offers f ON f.order_id=o.id
 GROUP BY o.id,e.occurred_at)
 SELECT count(*) FILTER(WHERE created_at<=$1),count(*) FILTER(WHERE accepted<=$1),count(*) FILTER(WHERE delivered_at<=$1),count(accepted),
 (SELECT count(*) FROM offers WHERE state IN ('PENDING','ASSIGNED')),
 (SELECT count(*) FROM outbox WHERE consumed_at IS NULL),
 percentile_cont(ARRAY[0.50,0.95,0.99]) WITHIN GROUP(ORDER BY extract(epoch FROM issued-ready)*1000),
 percentile_cont(ARRAY[0.50,0.95,0.99]) WITHIN GROUP(ORDER BY extract(epoch FROM accepted-ready)*1000) FROM stats`, startDB.Add(window)).Scan(&created, &inWindow, &done, &all, &active, &outstanding, &offerMS, &acceptMS)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PROFILE attempted=%d in_window_created=%d assigned=%d delivered=%d final_assigned=%d delivered=%d active=%d outstanding=%d failures=%d pings=%d elapsed=%s ready_offer_ms=%.2f ready_assign_ms=%.2f", n, created, inWindow, done, all, delivered.Load(), active, outstanding, failures.Load(), pings.Load(), elapsed, offerMS, acceptMS)
	if int(tracked.Load()) != n/10 || all != n || int(delivered.Load()) != n || active != 0 || outstanding != 0 || failures.Load() != 0 {
		t.Fatal("profile failed to drain")
	}
}
