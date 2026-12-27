//go:build integration

package dispatch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/Sudhanshushekhar6/Tomato/internal/teststore"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

type fixture struct {
	*Service
	t      *testing.T
	ctx    context.Context
	actors eval.Response
}

func setup(t *testing.T, capacity int) *fixture {
	t.Helper()
	stores, ns := teststore.Open(t)
	ctx := t.Context()
	if err := platform.Migrate(ctx, stores.DB); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewTokens(rand.Text()+rand.Text(), "tomato", "api")
	if err != nil {
		t.Fatal(err)
	}
	p := riders.Presence{DB: stores.DB, Redis: stores.Redis, Namespace: ns, RadiusKM: 5}
	svc := eval.Service{Presence: p, DB: stores.DB, Tokens: tokens, MaxActors: 10, MaxSlots: 10}
	a, err := svc.Create(ctx, eval.Request{Customers: 1, Restaurants: 1, Riders: 2, Capacity: capacity})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{New(p, ns+":match", slog.New(slog.DiscardHandler)), t, ctx, a}
	f.must(f.ensureGroup(ctx))
	f.must(p.Record(ctx, []riders.Ping{{Rider: a.Riders[0].ID}, {Rider: a.Riders[1].ID, Point: riders.Point{Lat: .01}}}))
	return f
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(f.ctx, q, args...)
	f.must(err)
}
func (f *fixture) check(q string, args ...any) {
	f.t.Helper()
	var ok bool
	f.must(f.db.QueryRow(f.ctx, q, args...).Scan(&ok))
	if !ok {
		f.t.Fatalf("failed invariant %s", q)
	}
}
func (f *fixture) work() work {
	return f.workAt(f.actors.Customers[0].ID, 0, 0, 0)
}
func (f *fixture) workAt(owner uuid.UUID, pickup, lat, lng float64) work {
	f.t.Helper()
	id := uuid.New()
	w := work{uuid.New(), id, 1, uuid.NewString()}
	f.exec(`INSERT INTO orders(id,customer_id,restaurant_id,pickup_lat,pickup_lng,drop_lat,drop_lng,total,status,dispatch_generation)
 VALUES($1,$2,$3,$4,0,$5,$6,100,'READY',1)`, id, owner, f.actors.Restaurants[0].ID, pickup, lat, lng)
	f.exec(`INSERT INTO payments(event_id,order_id,amount,signed_at,raw_digest) VALUES($1,$2,100,now(),'x')`, uuid.NewString(), id)
	f.exec(`INSERT INTO outbox(id,order_id,generation,kind,due_at,next_publish_at,trace_id)
 VALUES($1,$2,1,'MATCH',now(),now(),$3)`, w.ID, id, w.Trace)
	return w
}
func (f *fixture) actor(n int) auth.Principal {
	return auth.Principal{ID: f.actors.Riders[n].ID, Role: auth.Rider, Version: 1, ExpiresAt: time.Now().Add(time.Hour)}
}
func (f *fixture) audit() {
	f.t.Helper()
	f.check(`SELECT NOT EXISTS(SELECT FROM offers WHERE accepted_at IS NOT NULL GROUP BY order_id HAVING count(*)>1)
 AND NOT EXISTS(SELECT FROM offers WHERE accepted_at>=expires_at OR accepted_at<issued_at)
 AND NOT EXISTS(SELECT FROM offers WHERE state IN ('PENDING','ASSIGNED') GROUP BY order_id HAVING count(*)>1)
 AND NOT EXISTS(SELECT FROM offers WHERE state IN ('PENDING','ASSIGNED') GROUP BY rider_id,slot_no HAVING count(*)>1)
 AND NOT EXISTS(SELECT FROM orders o WHERE status='READY' AND NOT EXISTS(SELECT FROM offers WHERE order_id=o.id AND state IN ('PENDING','ASSIGNED'))
 AND NOT EXISTS(SELECT FROM outbox WHERE order_id=o.id AND generation=o.dispatch_generation AND consumed_at IS NULL AND dead_at IS NULL))`)
}

func race(n int, fn func(int) error) []error {
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { <-start; errs[i] = fn(i) })
	}
	close(start)
	wg.Wait()
	return errs
}

func TestDSP1Duplicates(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	msg := redis.XMessage{ID: "1-0", Values: w.envelope(f.stream).Values.(map[string]any)}
	// An insert and consumption fail together. The next attempt can reserve.
	f.exec("ALTER TABLE outbox ADD CONSTRAINT block_consume CHECK(consumed_at IS NULL)")
	if f.process(f.ctx, msg) == nil {
		t.Fatal("expected rollback")
	}
	f.check("SELECT count(*)=0 FROM offers")
	f.exec("ALTER TABLE outbox DROP CONSTRAINT block_consume")
	for _, err := range race(24, func(i int) error { return f.process(f.ctx, msg) }) {
		f.must(err)
	}
	f.check("SELECT count(*)=1 AND bool_and(rider_id=$1) FROM offers", f.actor(0).ID)
	f.check("SELECT consumed_at IS NOT NULL FROM outbox")
	f.audit()
}

func TestDSP2Capacity(t *testing.T) {
	for _, capacity := range []int{1, 2} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			f := setup(t, capacity)
			f.exec("UPDATE actors SET enabled=false WHERE id=$1", f.actor(1).ID)
			jobs := make([]work, 12)
			for i := range jobs {
				jobs[i] = f.work()
			}
			for _, err := range race(len(jobs), func(i int) error { return f.match(f.ctx, jobs[i]) }) {
				f.must(err)
			}
			f.check("SELECT count(*)=$1 FROM offers WHERE state='PENDING'", capacity)
			f.check("SELECT count(*)=$1 FROM outbox WHERE consumed_at IS NULL", len(jobs)-capacity)
			f.audit()
			a := f.actor(0)
			offers, err := f.Offers(f.ctx, a, a.ID)
			f.must(err)
			for _, o := range offers {
				_, err = f.Accept(f.ctx, a, a.ID, o.ID)
				f.must(err)
			}
			f.must(f.match(f.ctx, f.work()))
			f.check("SELECT count(*)=$1 AND bool_and(state='ASSIGNED') FROM offers", capacity)
			f.audit()
		})
	}
}

func (f *fixture) pending(ttl time.Duration) hold {
	w := f.work()
	h := hold{uuid.New(), w.Order, f.actor(0).ID}
	f.exec(`WITH stamp AS (SELECT clock_timestamp()+$4::bigint*interval '1 ms' AS deadline)
 INSERT INTO offers(id,order_id,rider_id,slot_no,search_round,state,issued_at,expires_at)
 SELECT $1,$2,$3,1,1,'PENDING',deadline-interval '30 seconds',deadline FROM stamp`, h.ID, h.Order, h.Rider, ttl.Milliseconds())
	f.exec("UPDATE outbox SET consumed_at=clock_timestamp() WHERE id=$1", w.ID)
	return h
}

func TestDSP3Deadline(t *testing.T) {
	for _, ttl := range []time.Duration{500 * time.Millisecond, 0, -time.Millisecond} {
		t.Run(ttl.String(), func(t *testing.T) {
			f := setup(t, 1)
			h := f.pending(ttl)
			errs := race(4, func(i int) error {
				if i > 0 {
					return f.expire(f.ctx)
				}
				_, err := f.Accept(f.ctx, f.actor(0), h.Rider, h.ID)
				return err
			})
			for _, err := range errs[1:] {
				f.must(err)
			}
			if ttl > 0 {
				f.must(errs[0])
				f.check("SELECT state='ASSIGNED' AND accepted_at<expires_at FROM offers")
			} else {
				if !errors.Is(errs[0], ErrUnavailable) {
					t.Fatal("late acceptance", errs[0])
				}
				f.check("SELECT state='EXPIRED' AND accepted_at IS NULL FROM offers")
				f.check("SELECT count(*)=1 FROM outbox WHERE generation=2 AND consumed_at IS NULL")
				f.must(f.relay(f.ctx))
				f.must(f.read(f.ctx, "next"))
				f.check("SELECT rider_id=$1 AND search_round=1 FROM offers WHERE state='PENDING'", f.actor(1).ID)
			}
			f.audit()
		})
	}
}

func TestDSP3BlockedPastDeadline(t *testing.T) {
	f := setup(t, 1)
	h := f.pending(350 * time.Millisecond)
	tx, err := f.db.Begin(f.ctx)
	f.must(err)
	defer tx.Rollback(f.ctx)
	_, err = tx.Exec(f.ctx, "SELECT id FROM orders WHERE id=$1 FOR UPDATE", h.Order)
	f.must(err)
	done := make(chan error, 1)
	go func() { _, err := f.Accept(f.ctx, f.actor(0), h.Rider, h.ID); done <- err }()
	time.Sleep(430 * time.Millisecond)
	f.must(tx.Commit(f.ctx))
	if err := <-done; !errors.Is(err, ErrUnavailable) {
		t.Fatal("blocked decision", err)
	}
	f.check("SELECT state='EXPIRED' AND accepted_at IS NULL FROM offers")
	f.audit()
}

func TestDSP4StaleWork(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	f.exec("UPDATE orders SET status='CANCELLED',cancel_reason='test',dispatch_generation=2 WHERE id=$1", w.Order)
	f.must(f.match(f.ctx, w))
	f.must(f.reconcile(f.ctx))
	f.check("SELECT count(*)=0 FROM offers")
	f.check("SELECT count(*)=1 AND bool_and(consumed_at IS NOT NULL) FROM outbox")
}

func TestDSP4EmptyAndOffline(t *testing.T) {
	f := setup(t, 1)
	f.exec("UPDATE actors SET enabled=false WHERE role='rider'")
	w := f.work()
	for i, seconds := range []int{2, 4, 8, 15, 15} {
		f.must(f.match(f.ctx, w))
		f.check(`SELECT empty_searches=$1 AND search_round=$1+1 FROM orders`, i+1)
		f.check(`SELECT count(*)=1 FROM order_events WHERE kind='NO_RIDER'`)
		f.check(`SELECT due_at>=created_at+$1::integer*interval '1 second'
 AND due_at<created_at+($1::integer+1)*interval '1 second' FROM outbox WHERE consumed_at IS NULL`, seconds)
		f.exec("UPDATE outbox SET due_at=now(),next_publish_at=now() WHERE consumed_at IS NULL")
		f.must(f.db.QueryRow(f.ctx, "SELECT id,generation FROM outbox WHERE consumed_at IS NULL").Scan(&w.ID, &w.Generation))
	}
	f.exec("UPDATE actors SET enabled=true WHERE role='rider'")
	f.must(f.client.ZRem(f.ctx, f.presence.Namespace+":seen", f.actor(0).ID.String()).Err())
	f.must(f.match(f.ctx, w))
	f.check("SELECT rider_id=$1 FROM offers", f.actor(1).ID)
	f.check("SELECT empty_searches=0 FROM orders")
	f.audit()
}
