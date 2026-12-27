//go:build integration

package dispatch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/google/uuid"
)

func (f *fixture) offerFor(w work, n int) uuid.UUID {
	f.t.Helper()
	f.must(f.match(f.ctx, w))
	a := f.actor(n)
	list, err := f.Offers(f.ctx, a, a.ID)
	f.must(err)
	for _, v := range list {
		if v.Order == w.Order {
			return v.ID
		}
	}
	f.t.Fatal("expected offer on requested rider")
	return uuid.Nil
}

func (f *fixture) take(id uuid.UUID) error {
	a := f.actor(0)
	_, err := f.Accept(f.ctx, a, a.ID, id)
	return err
}

func (f *fixture) moveOrder(w work, status string) error {
	a := f.actor(0)
	c := orders.Change{Status: status}
	if status == "CANCELLED" {
		a.ID = uuid.New()
		a.Role = auth.Admin
		c.Reason = "test"
		if _, err := f.db.Exec(f.ctx, "INSERT INTO actors(id,role) VALUES($1,'admin')", a.ID); err != nil {
			return err
		}
	}
	_, err := (orders.Service{DB: f.db}).Transition(f.ctx, a, w.Order, c, "route")
	return err
}

func (f *fixture) proposed() (work, work, uuid.UUID) {
	f.ConfigureRouting(true, false, 20)
	other := uuid.New()
	f.exec("INSERT INTO actors(id,role) VALUES($1,'customer')", other)
	a := f.workAt(other, 0, .008, .005)
	b := f.workAt(f.actors.Customers[0].ID, 0, .012, 0)
	f.must(f.take(f.offerFor(a, 0)))
	return a, b, f.offerFor(b, 0)
}

func TestBAT1Route(t *testing.T) {
	for _, cancel := range []bool{true, false} {
		f := setup(t, 3)
		a, b, id := f.proposed()
		for _, err := range race(8, func(int) error { return f.take(id) }) {
			f.must(err)
		}
		f.check("SELECT count(*)=2 AND bool_and((position=1)=(order_id=$1)) FROM route_stops WHERE released_at IS NULL", a.Order)
		f.offerFor(f.work(), 1)
		f.check("SELECT count(*)=2 FROM offers WHERE rider_id=$1 AND closed_at IS NULL", f.actor(0).ID)
		reader := tracking.Reader{DB: f.db, Locations: f.presence, SpeedKMH: 20}
		owner := auth.Principal{ID: f.actors.Customers[0].ID, Role: auth.Customer, Version: 1, ExpiresAt: time.Now().Add(time.Hour)}
		read := func() time.Duration {
			snap, err := reader.Read(f.ctx, owner, b.Order)
			f.must(err)
			raw, err := json.Marshal(snap)
			f.must(err)
			if strings.Contains(string(raw), a.Order.String()) || strings.Contains(string(raw), ":0.008") || snap.ETA == nil {
				t.Fatal("route privacy or ETA")
			}
			return time.Until(*snap.ETA)
		}
		if _, err := reader.Read(f.ctx, owner, a.Order); !errors.Is(err, auth.ErrNotFound) {
			t.Fatal("foreign stop visible")
		}
		before := read()
		if cancel {
			f.must(f.moveOrder(a, "CANCELLED"))
			if before-read() < 50*time.Second {
				t.Fatal("cancelled stop remains in ETA")
			}
			f.must(f.moveOrder(b, "PICKED_UP"))
		} else {
			f.must(f.moveOrder(a, "PICKED_UP"))
			f.must(f.moveOrder(b, "PICKED_UP"))
			picked := read()
			if before-picked < 100*time.Second {
				t.Fatal("pickup ETA")
			}
			f.must(f.moveOrder(a, "DELIVERED"))
			if picked-read() < 50*time.Second {
				t.Fatal("completed stop remains in ETA")
			}
		}
		f.must(f.moveOrder(b, "DELIVERED"))
		f.check("SELECT count(*)=0 FROM route_stops WHERE released_at IS NULL")
		f.check("SELECT count(*)=0 FROM offers WHERE rider_id=$1 AND closed_at IS NULL", f.actor(0).ID)
		f.audit()
	}
}

func TestBAT1Invalidation(t *testing.T) {
	for _, status := range []string{"PICKED_UP", "CANCELLED"} {
		for _, parallel := range []bool{false, true} {
			f := setup(t, 2)
			a, b, id := f.proposed()
			var err error
			if parallel {
				result := race(2, func(i int) error {
					if i == 0 {
						return f.moveOrder(a, status)
					}
					return f.take(id)
				})
				f.must(result[0])
				err = result[1]
			} else {
				f.must(f.moveOrder(a, status))
				err = f.take(id)
			}
			if errors.Is(err, ErrUnavailable) {
				f.check("SELECT state='CANCELLED' AND accepted_at IS NULL FROM offers WHERE id=$1", id)
				f.check("SELECT count(*)=1 FROM outbox WHERE order_id=$1 AND consumed_at IS NULL", b.Order)
			} else {
				f.must(err)
				if !parallel {
					t.Fatal("stale paired proposal accepted")
				}
			}
			if status == "CANCELLED" {
				f.check("SELECT count(*)=0 FROM routes WHERE closed_at IS NULL")
			}
			f.audit()
		}
	}
}

func TestBAT1Compatibility(t *testing.T) {
	f := setup(t, 2)
	f.ConfigureRouting(true, true, 20)
	a := f.workAt(f.actors.Customers[0].ID, 0, .01, 0)
	b := f.workAt(f.actors.Customers[0].ID, 0, -.01, 0)
	f.must(f.take(f.offerFor(a, 0)))
	f.offerFor(b, 1)
	f.check("SELECT count(*)=0 FROM offers WHERE paired_order_id IS NOT NULL")
	f.audit()
	f = setup(t, 2)
	a, b = f.work(), f.work()
	f.must(f.take(f.offerFor(a, 0)))
	id := uuid.New()
	f.exec(`INSERT INTO offers(id,order_id,rider_id,slot_no,search_round,state,issued_at,expires_at,paired_order_id)
 VALUES($1,$2,$3,2,1,'PENDING',now()-interval '31 seconds',now()-interval '1 second',$4)`, id, b.Order, f.actor(0).ID, a.Order)
	f.exec("UPDATE outbox SET consumed_at=now() WHERE id=$1", b.ID)
	f.must(f.expire(f.ctx))
	f.check("SELECT state='EXPIRED' FROM offers WHERE id=$1", id)
	f.check("SELECT count(*)=0 FROM routes")
	f.audit()
}

func TestBAT1Concurrent(t *testing.T) {
	f := setup(t, 2)
	f.ConfigureRouting(true, false, 20)
	f.must(f.take(f.offerFor(f.work(), 0)))
	jobs := make([]work, 8)
	for i := range jobs {
		jobs[i] = f.work()
	}
	for _, err := range race(len(jobs), func(i int) error { return f.match(f.ctx, jobs[i]) }) {
		f.must(err)
	}
	f.check("SELECT count(*)=1 FROM offers WHERE paired_order_id IS NOT NULL")
	f.check("SELECT count(*)=3 FROM offers WHERE closed_at IS NULL")
	f.audit()
}

func TestSUR1Expansion(t *testing.T) {
	f := setup(t, 1)
	f.ConfigureRouting(false, true, 20)
	local, far := f.actor(0), f.actor(1)
	f.must(f.presence.Record(f.ctx, []riders.Ping{{Rider: far.ID, Point: riders.Point{Lat: .06}}}))
	a, b, c := f.work(), f.work(), f.work()
	f.must(f.samplePressure(f.ctx))
	if f.surge.hot(riders.Point{}) {
		t.Fatal("one sample triggered surge")
	}
	f.must(f.samplePressure(f.ctx))
	if !f.surge.hot(riders.Point{}) || f.surge.hot(riders.Point{Lat: .06}) {
		t.Fatal("zone pressure")
	}
	f.offerFor(a, 0)
	f.offerFor(b, 1)
	f.check("SELECT count(*)=1 FROM offers WHERE rider_id=$1", local.ID)
	f.must(f.match(f.ctx, c))
	f.audit()
	f.surge.at = time.Now().Add(-21 * time.Second)
	if f.surge.hot(riders.Point{}) || f.surge.priority() != nil {
		t.Fatal("stale pressure")
	}
	f.surge.record(time.Now(), map[int]int{zone(riders.Point{}): 2}, map[int]int{zone(riders.Point{}): 1})
	if f.surge.hot(riders.Point{}) {
		t.Fatal("threshold must be strict")
	}
}

func TestSUR1Priority(t *testing.T) {
	f := setup(t, 1)
	f.ConfigureRouting(false, true, 20)
	// Give the cold zone supply. A lone waiting order with zero slots is hot.
	f.must(f.presence.Record(f.ctx, []riders.Ping{{Rider: f.actor(1).ID, Point: riders.Point{Lat: 1.01, Lng: .01}}}))
	cold := f.workAt(f.actors.Customers[0].ID, 1, 0, 0)
	oldest := f.work()
	for range 66 {
		f.work()
	}
	f.must(f.samplePressure(f.ctx))
	f.must(f.samplePressure(f.ctx))
	for i := range 3 {
		page, err := f.claim(f.ctx)
		f.must(err)
		seenCold, seenOld := false, false
		for _, l := range page {
			seenCold = seenCold || l.Order == cold.Order
			seenOld = seenOld || l.Order == oldest.Order
		}
		if seenCold != (i == 2) || i == 0 && !seenOld {
			t.Fatalf("claim %d cold=%v oldest hot=%v", i, seenCold, seenOld)
		}
	}
	f.audit()
}

func TestBAT1Sweep(t *testing.T) {
	f := setup(t, 2)
	a, b, id := f.proposed()
	f.must(f.moveOrder(a, "PICKED_UP"))
	rider := f.actor(0)
	list, err := f.Offers(f.ctx, rider, rider.ID)
	f.must(err)
	if len(list) != 0 {
		t.Fatal("stale proposal returned")
	}
	for _, err := range race(4, func(int) error { return f.expire(f.ctx) }) {
		f.must(err)
	}
	if !errors.Is(f.take(id), ErrUnavailable) {
		t.Fatal("swept pair still available")
	}
	f.check("SELECT state='CANCELLED' AND accepted_at IS NULL FROM offers WHERE id=$1", id)
	f.check("SELECT count(*)=1 FROM outbox WHERE order_id=$1 AND consumed_at IS NULL", b.Order)
	f.audit()
}

func TestBAT1NoChaining(t *testing.T) {
	f := setup(t, 3)
	a, _, id := f.proposed()
	f.must(f.take(id))
	f.must(f.moveOrder(a, "PICKED_UP"))
	f.must(f.moveOrder(a, "DELIVERED"))
	// The remaining unpicked order already participated in a plan.
	// Even a compatible customer must get another rider.
	f.offerFor(f.workAt(f.actors.Customers[0].ID, 0, .013, 0), 1)
	f.check("SELECT count(*)=1 FROM routes")
	f.audit()
}
