//go:build integration

package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type shop struct {
	*eval.Service
	eval.Response
	r                                     http.Handler
	admin, customer, kitchen, rider, body string
}

func setupShop(t *testing.T) *shop {
	t.Helper()
	s, r, _ := fixtures(t)
	ctx := t.Context()
	a, err := s.Create(ctx, eval.Request{Customers: 2, Restaurants: 2, Riders: 2, Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	var admin string
	err = platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		var err error
		admin, err = s.Tokens.AdminToken(ctx, tx, uuid.Nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return &shop{s, a, r, admin, a.Customers[0].Token, a.Restaurants[0].Token, a.Riders[0].Token, fmt.Sprintf(`{"restaurant_id":"%s","dropoff":{"lat":0,"lng":12.5},"total":100}`, a.Restaurants[0].ID)}
}

func (s *shop) call(path, token, body, key string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	method := "POST"
	if body == "" && !strings.HasSuffix(path, "/accept") {
		method = "GET"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		header := "Idempotency-Key"
		if path == hook {
			header = "X-Signature"
		}
		req.Header.Set(header, key)
	}
	s.r.ServeHTTP(w, req)
	return w
}

func (s *shop) sql(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *shop) assert(t *testing.T, q string, args ...any) {
	t.Helper()
	var ok bool
	err := s.DB.QueryRow(t.Context(), q, args...).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("invariant %s: %v", q, err)
	}
}

func requireOrder(t *testing.T, w *httptest.ResponseRecorder, code int, state string) string {
	t.Helper()
	var o orders.Order
	if w.Code != code || json.Unmarshal(w.Body.Bytes(), &o) != nil || o.Total != 100 || o.Status != state || o.ID == uuid.Nil {
		t.Fatalf("expected %d %s got %d %s", code, state, w.Code, o.Status)
	}
	return o.ID.String()
}

const createPath = "/api/orders"
const hook = "/api/payments/webhook"
const cancelOrder = `{"status":"CANCELLED","reason":"test"}`
const acceptOrder = `{"status":"ACCEPTED"}`
const readyOrder = `{"status":"READY"}`
const pickup = `{"status":"PICKED_UP"}`
const deliver = `{"status":"DELIVERED"}`

func (s *shop) place(t *testing.T) string {
	t.Helper()
	return requireOrder(t, s.call(createPath, s.customer, s.body, uuid.NewString()), 201, "PLACED")
}
func (s *shop) change(id, who, body string) *httptest.ResponseRecorder {
	return s.call(createPath+"/"+id+"/status", who, body, "")
}

func payment(id, event string) string {
	return fmt.Sprintf(`{ "type":"payment.succeeded", "id":"%s", "data":{"order_id":"%s","amount":100} }`, event, id) + "\n"
}
func signature(body string, offset int64) string {
	stamp := time.Now().Unix() + offset
	mac := hmac.New(sha256.New, []byte(os.Getenv("PAYMENT_WEBHOOK_SECRET")))
	fmt.Fprintf(mac, "%d.%s", stamp, body)
	return fmt.Sprintf("t=%d,v1=%x", stamp, mac.Sum(nil))
}
func (s *shop) pay(body string) *httptest.ResponseRecorder {
	return s.call(hook, "", body, signature(body, 0))
}

// Release all clients at once. Assertions run on the test goroutine.
func burst(n int, f func(int) *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
	start := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, n)
	for i := range n {
		go func() { <-start; done <- f(i) }()
	}
	close(start)
	out := make([]*httptest.ResponseRecorder, n)
	for i := range out {
		out[i] = <-done
	}
	return out
}

func TestORD1CreateOnce(t *testing.T) {
	s := setupShop(t)
	for _, key := range []string{"", "  ", strings.Repeat("k", 129)} {
		checkProblem(t, s.call(createPath, s.customer, s.body, key), 400)
	}
	for _, body := range []string{"null", s.body + "{}", strings.Replace(s.body, "100", "0", 1), strings.Replace(s.body, "100", "1.1", 1), strings.Replace(s.body, "12.5", "181", 1), strings.Replace(s.body, `"lat":0`, `"lat":null`, 1), `{"total":100,` + s.body[1:]} {
		checkProblem(t, s.call(createPath, s.customer, body, "k"), 400)
	}
	checkProblem(t, s.call(createPath, "", s.body, "k"), 401)
	for _, token := range []string{s.kitchen, s.rider, s.admin} {
		checkProblem(t, s.call(createPath, token, s.body, "k"), 403)
	}
	s.sql(t, "ALTER TABLE orders ADD CONSTRAINT fail_create CHECK(false)")
	checkProblem(t, s.call(createPath, s.customer, s.body, "k"), 503)
	s.assert(t, "SELECT count(*)=0 FROM create_keys")
	s.sql(t, "ALTER TABLE orders DROP CONSTRAINT fail_create")
	rs := burst(50, func(i int) *httptest.ResponseRecorder { return s.call(createPath, s.customer, s.body, "k") })
	id := requireOrder(t, rs[0], 201, "PLACED")
	for _, w := range rs {
		if w.Code != 201 || w.Body.String() != rs[0].Body.String() {
			t.Fatalf("divergent replay %d", w.Code)
		}
	}
	s.assert(t, `SELECT (SELECT count(*) FROM orders)=1 AND (SELECT count(*) FROM order_events)=1 AND (SELECT count(*) FROM create_keys)=1`)
	checkProblem(t, s.call(createPath, s.customer, strings.Replace(s.body, "100", "101", 1), "k"), 409)
	if requireOrder(t, s.call(createPath, s.Customers[1].Token, s.body, "k"), 201, "PLACED") == id {
		t.Fatal("shared key")
	}
	requireOrder(t, s.change(id, s.customer, cancelOrder), 200, "CANCELLED")
	same := fmt.Sprintf(`{"total":100,"restaurant_id":"%s","dropoff":{"lng":12.50,"lat":-0}}`, s.Restaurants[0].ID)
	if requireOrder(t, s.call(createPath, s.customer, same, "k"), 201, "PLACED") != id {
		t.Fatal("mutated replay")
	}
	requireOrder(t, s.call(createPath+"/"+id, s.customer, "", ""), 200, "CANCELLED")
}

func TestPAY1PAY2(t *testing.T) {
	s := setupShop(t)
	id := s.place(t)
	body := payment(id, "success")
	for _, sig := range []string{"", "bad", signature(body+" ", 0), signature(body, -310), signature(body, 310)} {
		checkProblem(t, s.call(hook, "", body, sig), 401)
	}
	for _, bad := range []string{strings.Replace(body, "succeeded", "failed", 1), body + "{}", `{"id":"a",` + body[1:]} {
		checkProblem(t, s.pay(bad), 400)
	}
	checkProblem(t, s.pay(payment(uuid.NewString(), "success")), 404)
	checkProblem(t, s.pay(strings.Replace(body, "100", "99", 1)), 409)
	checkProblem(t, s.change(id, s.kitchen, acceptOrder), 409)
	s.sql(t, "ALTER TABLE order_events ADD CONSTRAINT fail_paid CHECK(kind!='PAID')")
	checkProblem(t, s.pay(body), 503)
	s.assert(t, "SELECT count(*)=0 FROM payments")
	s.sql(t, "ALTER TABLE order_events DROP CONSTRAINT fail_paid")
	wins := 0
	for _, w := range burst(24, func(i int) *httptest.ResponseRecorder { return s.pay(body) }) {
		if w.Code == 200 && w.Body.String() == `{"received":true}` {
			wins++
		} else {
			checkProblem(t, w, 409)
		}
	}
	if wins != 1 {
		t.Fatal(wins)
	}
	checkProblem(t, s.call(hook, "", body, signature(body, -5)), 409)
	checkProblem(t, s.pay(payment(id, "another")), 409)
	checkProblem(t, s.pay(payment(s.place(t), "success")), 409)
	s.assert(t, `SELECT (SELECT count(*) FROM payments)=1 AND (SELECT count(*) FROM order_events WHERE kind='PAID')=1 AND version=2 AND status='PLACED' FROM orders WHERE id=$1`, id)
}

func TestORD2REC1(t *testing.T) {
	s := setupShop(t)
	id := s.place(t)
	path := createPath + "/" + id
	for _, token := range []string{s.customer, s.kitchen, s.admin} {
		requireOrder(t, s.call(path, token, "", ""), 200, "PLACED")
	}
	for _, token := range []string{s.Customers[1].Token, s.Restaurants[1].Token, s.rider} {
		checkProblem(t, s.call(path, token, "", ""), 404)
	}
	checkProblem(t, s.change(id, s.Restaurants[1].Token, acceptOrder), 404)
	checkProblem(t, s.change(id, s.Customers[1].Token, cancelOrder), 404)
	checkProblem(t, s.change(id, s.customer, acceptOrder), 403)
	checkProblem(t, s.change(id, s.rider, cancelOrder), 403)
	checkProblem(t, s.change(id, s.kitchen, readyOrder), 409)
	checkProblem(t, s.change(id, s.kitchen, `{"status":"ACCEPTED","reason":null}`), 400)
	for _, reason := range []string{"", "  ", strings.Repeat("x", 257)} {
		checkProblem(t, s.change(id, s.customer, fmt.Sprintf(`{"status":"CANCELLED","reason":"%s"}`, reason)), 400)
	}
	if s.pay(payment(id, "e")).Code != 200 {
		t.Fatal("payment")
	}
	requireOrder(t, s.change(id, s.kitchen, acceptOrder), 200, "ACCEPTED")
	checkProblem(t, s.change(id, s.kitchen, acceptOrder), 409)
	checkProblem(t, s.change(id, s.customer, cancelOrder), 409)
	s.sql(t, "ALTER TABLE outbox ADD CONSTRAINT fail_ready CHECK(false)")
	checkProblem(t, s.change(id, s.kitchen, readyOrder), 503)
	s.assert(t, "SELECT status='ACCEPTED' AND version=3 AND dispatch_generation=0 AND NOT EXISTS(SELECT FROM outbox) AND (SELECT count(*) FROM order_events)=3 FROM orders WHERE id=$1", id)
	s.sql(t, "ALTER TABLE outbox DROP CONSTRAINT fail_ready")
	// Router has no queue client. READY must depend solely on PostgreSQL.
	wins := 0
	for _, w := range burst(16, func(i int) *httptest.ResponseRecorder { return s.change(id, s.kitchen, readyOrder) }) {
		if w.Code == 200 {
			requireOrder(t, w, 200, "READY")
			wins++
		} else {
			checkProblem(t, w, 409)
		}
	}
	if wins != 1 {
		t.Fatal(wins)
	}
	s.assert(t, `SELECT count(*)=1 FROM outbox b JOIN orders o ON o.id=b.order_id WHERE b.generation=o.dispatch_generation AND b.generation=1 AND kind='MATCH' AND next_publish_at=due_at AND consumed_at IS NULL AND length(trace_id)>0`)
	checkProblem(t, s.change(id, s.rider, pickup), 404)
	checkProblem(t, s.change(id, s.kitchen, cancelOrder), 409)
	s.reserve(t, id)
	checkProblem(t, s.change(id, s.rider, pickup), 404)
	s.assign(t, id)
	requireOrder(t, s.call(path, s.rider, "", ""), 200, "READY")
	checkProblem(t, s.change(id, s.Riders[1].Token, pickup), 404)
	checkProblem(t, s.change(id, s.rider, deliver), 409)
	requireOrder(t, s.change(id, s.rider, pickup), 200, "PICKED_UP")
	checkProblem(t, s.change(id, s.admin, cancelOrder), 409)
	requireOrder(t, s.change(id, s.rider, deliver), 200, "DELIVERED")
	checkProblem(t, s.call(path, s.rider, "", ""), 404)
	checkProblem(t, s.change(id, s.admin, cancelOrder), 409)
	s.assert(t, `SELECT delivered_at IS NOT NULL AND version=6 AND (SELECT count(*) FROM order_events)=6 AND (SELECT state='COMPLETED' FROM offers) FROM orders WHERE id=$1`, id)
}

func (s *shop) reserve(t *testing.T, id string) {
	s.sql(t, `INSERT INTO offers(order_id,rider_id,slot_no,search_round,state,issued_at,expires_at)
 VALUES($1,$2,1,1,'PENDING',now(),now()+interval '30s')`, id, s.Riders[0].ID)
}
func (s *shop) assign(t *testing.T, id string) {
	s.sql(t, `UPDATE offers SET state='ASSIGNED',accepted_at=issued_at WHERE order_id=$1`, id)
}

func TestORD2ConflictingTransitions(t *testing.T) {
	s := setupShop(t)
	id := s.place(t)
	if s.pay(payment(id, id)).Code != 200 {
		t.Fatal("payment")
	}
	wins := 0
	for _, w := range burst(2, func(i int) *httptest.ResponseRecorder {
		if i == 0 {
			return s.change(id, s.customer, cancelOrder)
		}
		return s.change(id, s.kitchen, acceptOrder)
	}) {
		if w.Code == 200 {
			wins++
		} else {
			checkProblem(t, w, 409)
		}
	}
	if wins != 1 {
		t.Fatal(wins)
	}
	s.assert(t, `SELECT version=3 AND (SELECT count(*) FROM order_events)=3 AND status IN ('CANCELLED','ACCEPTED')
 AND (status='CANCELLED')=review_required FROM orders JOIN payments ON orders.id=order_id WHERE order_id=$1`, id)
}

func TestORD2PAY2Cancellation(t *testing.T) {
	s := setupShop(t)
	for i := range 10 {
		id := s.place(t)
		for _, w := range burst(2, func(j int) *httptest.ResponseRecorder {
			if j == 0 {
				return s.pay(payment(id, id))
			}
			return s.change(id, s.customer, cancelOrder)
		}) {
			if w.Code != 200 {
				t.Fatalf("race %d: %d", i, w.Code)
			}
		}
		s.assert(t, `SELECT review_required AND status='CANCELLED' AND version=3 FROM payments JOIN orders ON orders.id=order_id WHERE order_id=$1`, id)
	}
	for _, mode := range []string{"late", "kitchen", "pending", "assigned"} {
		id := s.place(t)
		actor := s.admin
		if mode == "late" {
			requireOrder(t, s.change(id, s.kitchen, cancelOrder), 200, "CANCELLED")
			if s.pay(payment(id, id)).Code != 200 {
				t.Fatal("late")
			}
		} else {
			if s.pay(payment(id, id)).Code != 200 {
				t.Fatal("pay")
			}
			requireOrder(t, s.change(id, s.kitchen, acceptOrder), 200, "ACCEPTED")
			if mode == "kitchen" {
				actor = s.kitchen
			} else {
				requireOrder(t, s.change(id, s.kitchen, readyOrder), 200, "READY")
				s.reserve(t, id)
				if mode == "assigned" {
					s.assign(t, id)
				}
			}
			requireOrder(t, s.change(id, actor, cancelOrder), 200, "CANCELLED")
		}
		checkProblem(t, s.change(id, s.admin, cancelOrder), 409)
		s.assert(t, `SELECT review_required AND cancel_reason='test' AND NOT EXISTS(SELECT FROM outbox WHERE order_id=$1 AND generation=dispatch_generation) AND NOT EXISTS(SELECT FROM offers WHERE order_id=$1 AND state!='CANCELLED') FROM payments JOIN orders ON orders.id=order_id WHERE order_id=$1`, id)
	}
}
