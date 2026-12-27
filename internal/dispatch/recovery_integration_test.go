//go:build integration

package dispatch

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func (f *fixture) readPending() redis.XMessage {
	f.t.Helper()
	entries, err := f.client.XReadGroup(f.ctx, &redis.XReadGroupArgs{Streams: []string{f.stream, ">"}, Group: group, Consumer: "abandoned", Count: 1, Block: time.Second}).Result()
	f.must(err)
	return entries[0].Messages[0]
}
func (f *fixture) age(m redis.XMessage) {
	f.t.Helper()
	f.must(f.client.Do(f.ctx, "XCLAIM", f.stream, group, "abandoned", 0, m.ID, "IDLE", 31000, "JUSTID").Err())
}

func TestREC1LeaseAndDuplicatePublish(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	var wg sync.WaitGroup
	var pages [2][]lease
	var errs [2]error
	for i := range pages {
		wg.Go(func() { pages[i], errs[i] = f.claim(f.ctx) })
	}
	wg.Wait()
	for _, err := range errs {
		f.must(err)
	}
	all := append(pages[0], pages[1]...)
	if len(all) != 1 || all[0].ID != w.ID {
		t.Fatal("lease ownership")
	}
	// Crash after XADD, before recording success. Simulate lease expiry.
	f.must(f.client.XAdd(f.ctx, w.envelope(f.stream)).Err())
	f.exec("UPDATE outbox SET lease_until=clock_timestamp()-interval '1 second'")
	page, err := f.claim(f.ctx)
	f.must(err)
	if len(page) != 1 || page[0].Token == all[0].Token {
		t.Fatal("abandoned lease")
	}
	f.must(f.finish(f.ctx, []publication{{all[0], true}}))
	f.check("SELECT lease_token=$1 AND published_at IS NULL FROM outbox", page[0].Token)
	f.must(f.client.XAdd(f.ctx, w.envelope(f.stream)).Err())
	f.must(f.finish(f.ctx, []publication{{page[0], true}}))
	f.check("SELECT attempts=2 AND published_at IS NOT NULL AND lease_token IS NULL AND next_publish_at>now()+interval '25s' FROM outbox")
	for _, err := range race(2, func(i int) error { return f.read(f.ctx, uuid.NewString()) }) {
		f.must(err)
	}
	f.check("SELECT count(*)=1 FROM offers")
	f.check("SELECT consumed_at IS NOT NULL FROM outbox")
	f.audit()
}

func TestREC2AbandonedMessages(t *testing.T) {
	for _, stage := range []string{"before", "after"} {
		t.Run(stage, func(t *testing.T) {
			f := setup(t, 1)
			f.work()
			f.must(f.relay(f.ctx))
			m := f.readPending()
			if stage == "after" {
				f.must(f.process(f.ctx, m))
			}
			f.age(m)
			_, err := f.reclaim(f.ctx, "restarted", "0-0")
			f.must(err)
			if f.metrics.Reclaimed.Load() != 1 {
				t.Fatal("no reclaim")
			}
			f.check("SELECT count(*)=1 FROM offers")
			f.check("SELECT consumed_at IS NOT NULL FROM outbox")
			pending, err := f.client.XPending(f.ctx, f.stream, group).Result()
			f.must(err)
			if pending.Count != 0 {
				t.Fatal("ack missing")
			}
			f.audit()
		})
	}
}

func TestREC2TrimmingAndStreamLoss(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	f.must(f.relay(f.ctx))
	m := f.readPending()
	for range 150 {
		f.must(f.client.XAdd(f.ctx, w.envelope(f.stream)).Err())
	}
	f.must(f.monitor(f.ctx))
	if f.client.XLen(f.ctx, f.stream).Val() != 151 {
		t.Fatal("trimmed pending or undelivered entry")
	}
	f.must(f.client.Del(f.ctx, f.stream).Err())
	f.must(f.read(f.ctx, "new"))
	f.exec("UPDATE outbox SET next_publish_at=now()")
	f.must(f.relay(f.ctx))
	f.must(f.read(f.ctx, "new"))
	f.check("SELECT count(*)=1 FROM offers")
	f.must(f.process(f.ctx, m))
	f.audit()
}

func TestREC3Outages(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	// Force publication failure in this test namespace. No unrelated keys touched.
	f.must(f.client.Set(f.ctx, f.stream, "wrong type", 0).Err())
	if f.relay(f.ctx) == nil {
		t.Fatal("expected XADD failure")
	}
	f.check("SELECT publish_failures=1 AND payload_failures=0 AND lease_token IS NULL AND next_publish_at>now() AND consumed_at IS NULL FROM outbox")
	f.must(f.client.Del(f.ctx, f.stream).Err())
	f.must(f.ensureGroup(f.ctx))
	f.exec("UPDATE outbox SET next_publish_at=now()")
	f.must(f.relay(f.ctx))
	m := f.readPending()
	f.must(f.client.Set(f.ctx, f.presence.Namespace+":seen", "wrong type", 0).Err())
	if f.handle(f.ctx, m) == nil {
		t.Fatal("expected failed presence lookup")
	}
	f.must(f.client.Del(f.ctx, f.presence.Namespace+":seen").Err())
	f.must(f.presence.Record(f.ctx, []riders.Ping{{Rider: f.actor(0).ID}}))
	// Make durable work unreadable inside the private schema.
	f.exec("ALTER TABLE outbox RENAME TO unavailable_outbox")
	if f.handle(f.ctx, m) == nil {
		t.Fatal("expected SQL failure")
	}
	f.exec("ALTER TABLE unavailable_outbox RENAME TO outbox")
	if f.client.XPending(f.ctx, f.stream, group).Val().Count != 1 {
		t.Fatal("ack before durable processing")
	}
	f.check("SELECT payload_failures=0 AND dead_at IS NULL AND consumed_at IS NULL FROM outbox WHERE id=$1", w.ID)
	f.age(m)
	_, err := f.reclaim(f.ctx, "recovered", "0-0")
	f.must(err)
	f.check("SELECT count(*)=1 FROM offers")
	f.audit()
}

func TestREC3LockWaitAndRollback(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	a := f.actor(0)
	tx, err := f.db.Begin(f.ctx)
	f.must(err)
	defer tx.Rollback(f.ctx)
	_, err = tx.Exec(f.ctx, "SELECT actor_id FROM riders WHERE actor_id=$1 FOR UPDATE", a.ID)
	f.must(err)
	done := make(chan error, 1)
	go func() { done <- f.match(f.ctx, w) }()
	// Wait for the matcher to hold the order, then exceed lock_timeout.
	deadline := time.Now().Add(3 * time.Second)
	for {
		var held bool
		f.must(f.db.QueryRow(f.ctx, "SELECT NOT EXISTS(SELECT FROM orders WHERE id=$1 FOR UPDATE SKIP LOCKED)", w.Order).Scan(&held))
		if held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("matcher did not reach the order lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(850 * time.Millisecond)
	f.must(tx.Commit(f.ctx))
	f.must(<-done)
	offers, err := f.Offers(f.ctx, a, a.ID)
	f.must(err)
	if len(offers) != 1 {
		t.Fatal("missing reservation after lock timeout")
	}
	f.exec("ALTER TABLE order_events ADD CONSTRAINT fail_assignment CHECK(kind!='ASSIGNED')")
	if _, err = f.Accept(f.ctx, a, a.ID, offers[0].ID); err == nil {
		t.Fatal("expected failed assignment")
	}
	f.check("SELECT state='PENDING' AND accepted_at IS NULL FROM offers")
	f.exec("ALTER TABLE order_events DROP CONSTRAINT fail_assignment")
	_, err = f.Accept(f.ctx, a, a.ID, offers[0].ID)
	f.must(err)
	f.check("SELECT count(*)=1 FROM order_events WHERE kind='ASSIGNED'")
	f.audit()
}

func TestREC3ExpiryRollback(t *testing.T) {
	f := setup(t, 1)
	f.pending(0)
	f.exec("ALTER TABLE outbox ADD CONSTRAINT fail_expiry CHECK(generation=1)")
	if f.expire(f.ctx) == nil {
		t.Fatal("expected failure to schedule")
	}
	f.check("SELECT state='PENDING' AND closed_at IS NULL FROM offers")
	f.check("SELECT dispatch_generation=1 FROM orders")
	f.exec("ALTER TABLE outbox DROP CONSTRAINT fail_expiry")
	f.must(f.expire(f.ctx))
	f.check("SELECT state='EXPIRED' AND closed_at IS NOT NULL FROM offers")
	f.audit()
}

func TestREC3PoisonAndReconcile(t *testing.T) {
	f := setup(t, 1)
	w := f.work()
	f.must(f.client.XAdd(f.ctx, &redis.XAddArgs{Stream: f.stream, Values: map[string]any{"outbox_id": "bad"}}).Err())
	f.must(f.read(f.ctx, "worker"))
	f.check("SELECT count(*)=1 FROM dispatch_quarantine")
	malformed := w
	malformed.Generation++
	f.must(f.client.XAdd(f.ctx, malformed.envelope(f.stream)).Err())
	m := f.readPending()
	for range 4 {
		if !errors.Is(f.handle(f.ctx, m), errPayload) {
			t.Fatal("early quarantine")
		}
	}
	f.check("SELECT payload_failures=4 AND dead_at IS NULL FROM outbox")
	f.must(f.handle(f.ctx, m))
	f.check("SELECT payload_failures=5 AND dead_at IS NOT NULL AND consumed_at IS NULL FROM outbox")
	f.must(f.reconcile(f.ctx))
	f.check("SELECT dispatch_generation=1 FROM orders")
	f.must(Replay(f.ctx, f.db, w.ID))
	if Replay(f.ctx, f.db, w.ID) == nil {
		t.Fatal("replayed old quarantine")
	}
	f.check("SELECT dispatch_generation=2 FROM orders")
	f.exec("UPDATE outbox SET consumed_at=now() WHERE generation=2")
	for _, err := range race(3, func(i int) error { return f.reconcile(f.ctx) }) {
		f.must(err)
	}
	f.check("SELECT dispatch_generation=3 FROM orders")
	f.check("SELECT count(*)=1 FROM outbox WHERE dead_at IS NULL AND consumed_at IS NULL")
	f.must(f.relay(f.ctx))
	f.must(f.read(f.ctx, "worker"))
	f.check("SELECT count(*)=1 FROM offers")
	f.audit()
}
