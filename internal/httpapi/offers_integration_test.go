//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func (s *shop) workers(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for range 2 {
		p := s.Presence
		pool, err := pgxpool.NewWithConfig(ctx, s.DB.Config())
		if err != nil {
			t.Fatal(err)
		}
		p.DB = pool
		worker := dispatch.New(p, p.Namespace+":match", slog.New(slog.DiscardHandler))
		wg.Go(func() { defer pool.Close(); worker.Run(ctx) })
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
}

func pollPath(r eval.Actor) string              { return "/api/riders/" + r.ID.String() + "/offers" }
func acceptPath(r eval.Actor, id string) string { return pollPath(r) + "/" + id + "/accept" }

func (s *shop) ready(t *testing.T) string {
	t.Helper()
	id := s.place(t)
	if s.pay(payment(id, id)).Code != 200 {
		t.Fatal("pay")
	}
	requireOrder(t, s.change(id, s.kitchen, acceptOrder), 200, "ACCEPTED")
	requireOrder(t, s.change(id, s.kitchen, readyOrder), 200, "READY")
	return id
}
func (s *shop) waitOffer(t *testing.T, r eval.Actor, id string) string {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		w := s.call(pollPath(r), r.Token, "", "")
		var response map[string][]map[string]string
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response) != 1 || response["offers"] == nil {
			t.Fatal("poll contract", w.Code)
		}
		for _, entry := range response["offers"] {
			if len(entry) != 2 || entry["offer_id"] == "" || entry["order_id"] == "" {
				t.Fatal("wrong offer shape")
			}
			if entry["order_id"] == id {
				return entry["offer_id"]
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("offer timeout")
	return ""
}

func TestDSP1HTTP(t *testing.T) {
	s := setupShop(t)
	s.workers(t)
	r, other := s.Riders[0], s.Riders[1]
	if w := s.call(pollPath(r), r.Token, "", ""); w.Code != 200 || w.Body.String() != `{"offers":[]}` {
		t.Fatal("empty offers")
	}
	checkProblem(t, s.call(pollPath(r), "", "", ""), 401)
	checkProblem(t, s.call(pollPath(r), s.customer, "", ""), 403)
	checkProblem(t, s.call(pollPath(r), other.Token, "", ""), 404)
	if s.call(location(r.ID), r.Token, `{"lat":0,"lng":0}`, "").Code != 204 {
		t.Fatal("ping")
	}
	id := s.ready(t)
	offer := s.waitOffer(t, r, id)
	path := acceptPath(r, offer)
	checkProblem(t, s.call(path, "", "", ""), 401)
	checkProblem(t, s.call(path, s.kitchen, "", ""), 403)
	checkProblem(t, s.call(path, other.Token, "", ""), 404)
	checkProblem(t, s.call(acceptPath(other, offer), other.Token, "", ""), 404)
	checkProblem(t, s.call(path, r.Token, "{}", ""), 400)
	checkProblem(t, s.call(acceptPath(r, uuid.NewString()), r.Token, "", ""), 404)
	if err := s.Presence.Redis.ZRem(t.Context(), s.Presence.Namespace+":seen", r.ID.String()).Err(); err != nil {
		t.Fatal(err)
	}
	checkProblem(t, s.call(path, r.Token, "", ""), 409)
	if s.call(location(r.ID), r.Token, `{"lat":0,"lng":0}`, "").Code != 204 {
		t.Fatal("refresh")
	}
	for _, w := range burst(20, func(i int) *httptest.ResponseRecorder { return s.call(path, r.Token, "", "") }) {
		if requireOrder(t, w, 200, "READY") != id {
			t.Fatal("wrong assignment")
		}
	}
	s.assert(t, "SELECT count(*)=1 FROM order_events WHERE kind='ASSIGNED'")
	s.assert(t, "SELECT count(*)=1 AND bool_and(state='ASSIGNED') FROM offers")
	requireOrder(t, s.change(id, r.Token, pickup), 200, "PICKED_UP")
	requireOrder(t, s.call(path, r.Token, "", ""), 200, "PICKED_UP")
	requireOrder(t, s.change(id, r.Token, deliver), 200, "DELIVERED")
	checkProblem(t, s.call(path, r.Token, "", ""), 409)
	s.assert(t, "SELECT state='COMPLETED' FROM offers")
	id = s.ready(t)
	path = acceptPath(r, s.waitOffer(t, r, id))
	for _, w := range burst(2, func(i int) *httptest.ResponseRecorder {
		if i == 0 {
			return s.change(id, s.admin, cancelOrder)
		}
		return s.call(path, r.Token, "", "")
	}) {
		if w.Code != 200 && w.Code != 409 {
			t.Fatal(w.Code)
		}
	}
	s.assert(t, "SELECT status='CANCELLED' AND state='CANCELLED' FROM orders o JOIN offers f ON f.order_id=o.id WHERE o.id=$1", id)
	checkProblem(t, s.call(path, r.Token, "", ""), 409)
	s.audit(t)
}

func TestDSP4CancellationAndPickup(t *testing.T) {
	s := setupShop(t)
	s.workers(t)
	r := s.Riders[0]
	if s.call(location(r.ID), r.Token, `{"lat":0,"lng":0}`, "").Code != 204 {
		t.Fatal("ping")
	}
	id := s.ready(t)
	path := acceptPath(r, s.waitOffer(t, r, id))
	requireOrder(t, s.change(id, s.admin, cancelOrder), 200, "CANCELLED")
	checkProblem(t, s.call(path, r.Token, "", ""), 409)
	s.assert(t, "SELECT state='CANCELLED' AND accepted_at IS NULL FROM offers WHERE order_id=$1", id)
	id = s.ready(t)
	path = acceptPath(r, s.waitOffer(t, r, id))
	requireOrder(t, s.call(path, r.Token, "", ""), 200, "READY")
	wins := 0
	for _, w := range burst(2, func(i int) *httptest.ResponseRecorder {
		if i == 0 {
			return s.change(id, s.admin, cancelOrder)
		}
		return s.change(id, r.Token, pickup)
	}) {
		switch w.Code {
		case 200:
			wins++
		case 409, 404:
		default:
			t.Fatal(w.Code)
		}
	}
	if wins != 1 {
		t.Fatal("conflicting mutations")
	}
	s.assert(t, `SELECT (status='CANCELLED' AND state='CANCELLED' OR status='PICKED_UP' AND state='ASSIGNED')
 AND accepted_at IS NOT NULL FROM orders o JOIN offers f ON o.id=f.order_id WHERE o.id=$1`, id)
	s.audit(t)
}

func TestDSP3LateHTTP(t *testing.T) {
	s := setupShop(t)
	id := s.ready(t)
	r := s.Riders[0]
	offer := uuid.NewString()
	s.sql(t, `INSERT INTO offers(id,order_id,rider_id,slot_no,search_round,state,issued_at,expires_at)
 VALUES($1,$2,$3,1,1,'PENDING',now()-interval '30 seconds',now())`, offer, id, r.ID)
	s.sql(t, "UPDATE outbox SET consumed_at=now()")
	if w := s.call(pollPath(r), r.Token, "", ""); w.Body.String() != `{"offers":[]}` {
		t.Fatal("overdue visible")
	}
	checkProblem(t, s.call(acceptPath(r, offer), r.Token, "", ""), 409)
	s.assert(t, `SELECT state='EXPIRED' AND accepted_at IS NULL AND
 (SELECT count(*) FROM outbox WHERE consumed_at IS NULL AND generation=2)=1 FROM offers`)
	s.workers(t)
	s.waitOffer(t, s.Riders[1], id)
	s.audit(t)
}

// Audit the complete reservation history including already released slots.
const violations = `WITH spans AS (
 SELECT *,lag(coalesce(closed_at,'infinity')) OVER(PARTITION BY rider_id,slot_no ORDER BY issued_at,id) AS previous_end FROM offers),
 faults AS (
 SELECT order_id FROM offers WHERE accepted_at IS NOT NULL GROUP BY order_id HAVING count(*)>1
 UNION ALL SELECT order_id FROM offers WHERE state IN ('PENDING','ASSIGNED') GROUP BY order_id HAVING count(*)>1
 UNION ALL SELECT order_id FROM spans WHERE issued_at<previous_end OR accepted_at>=expires_at OR accepted_at<issued_at
 UNION ALL SELECT f.order_id FROM offers f JOIN orders o ON f.order_id=o.id
 WHERE NOT EXISTS(SELECT FROM payments WHERE order_id=f.order_id) OR
 (state='PENDING' AND o.status!='READY') OR (state='ASSIGNED' AND o.status NOT IN ('READY','PICKED_UP'))
 UNION ALL SELECT rider_id FROM offers WHERE state IN ('PENDING','ASSIGNED') GROUP BY rider_id
 HAVING count(*)>(SELECT count(*) FROM rider_slots s WHERE s.rider_id=offers.rider_id)
 UNION ALL SELECT id FROM orders o WHERE status='READY'
 AND NOT EXISTS(SELECT FROM offers WHERE order_id=o.id AND state IN ('PENDING','ASSIGNED'))
 AND NOT EXISTS(SELECT FROM outbox WHERE order_id=o.id AND generation=o.dispatch_generation AND consumed_at IS NULL AND dead_at IS NULL)
 UNION ALL SELECT order_id FROM order_events WHERE kind IN ('ASSIGNED','DELIVERED') GROUP BY order_id,kind HAVING count(*)>1
 UNION ALL SELECT f.order_id FROM offers f WHERE accepted_at IS NOT NULL AND NOT EXISTS
 (SELECT FROM order_events e WHERE e.order_id=f.order_id AND e.kind='ASSIGNED' AND e.actor_id=f.rider_id)
 ) SELECT count(*)=0 FROM faults`

func (s *shop) audit(t *testing.T) { t.Helper(); s.assert(t, violations) }
