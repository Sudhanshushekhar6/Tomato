//go:build integration

package httpapi

import (
	"fmt"
	"math"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func location(id uuid.UUID) string { return "/api/riders/" + id.String() + "/location" }

func TestLOC1LogRedaction(t *testing.T) {
	svc, r, logs := fixtures(t)
	a, err := svc.Create(t.Context(), eval.Request{Riders: 1, Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	rider := a.Riders[0]
	s := shop{r: r}
	if w := s.call(location(rider.ID), rider.Token, `{"lat":12.123456,"lng":123.456789}`, ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	checkProblem(t, s.call(location(rider.ID), rider.Token, `{"lat":12.123456,"lng":999.999999}`, ""), 400)
	for _, v := range []string{rider.Token, "12.123456", "123.456789", "999.999999"} {
		if strings.Contains(logs.String(), v) {
			t.Fatal("sensitive location information in logs")
		}
	}
}

func TestLOC1AuthorizationAndPings(t *testing.T) {
	s := setupShop(t)
	ctx := t.Context()
	p := s.Presence
	id := s.Riders[0].ID
	path := location(id)
	body := `{"lat":12.3456,"lng":120.1234}`
	latest := func() riders.Observation {
		t.Helper()
		m, err := p.Latest(ctx, []uuid.UUID{id})
		if err != nil || !m[id].Usable() {
			t.Fatalf("missing fresh sample: %v", err)
		}
		return m[id]
	}
	seed := latest()
	checkProblem(t, s.call(path, "", body, ""), 401)
	for _, who := range []string{s.customer, s.kitchen, s.admin} {
		checkProblem(t, s.call(path, who, body, ""), 403)
	}
	checkProblem(t, s.call(path, s.Riders[1].Token, body, ""), 404)
	checkProblem(t, s.call("/api/riders/bad/location", s.rider, body, ""), 400)
	for _, bad := range []string{"null", "{}", body + "{}", `{"lat":1}`, `{"lat":null,"lng":1}`, `{"lat":86,"lng":0}`, `{"lat":-85.052,"lng":0}`, `{"lat":0,"lng":180.1}`, `{"lat":0,"lng":-181}`, `{"lat":0,"lng":1e999}`, `{"lat":1,"lat":2,"lng":3}`, `{"lat":1,"lng":1,"timestamp":0}`} {
		checkProblem(t, s.call(path, s.rider, bad, ""), 400)
	}
	if latest().ObservedAt != seed.ObservedAt {
		t.Fatal("invalid ping refreshed heartbeat")
	}
	for _, w := range burst(32, func(i int) *httptest.ResponseRecorder {
		return s.call(path, s.rider, fmt.Sprintf(`{"lat":%d,"lng":%d}`, i, 100+i), "")
	}) {
		if w.Code != 204 || w.Body.Len() != 0 {
			t.Fatalf("ping returned %d", w.Code)
		}
	}
	if v := latest(); math.Abs(v.Lng-v.Lat-100) > .00002 {
		t.Fatal("mixed observations")
	}
	for _, b := range []string{body, body, `{"lat":0,"lng":0}`, body} {
		if w := s.call(path, s.rider, b, ""); w.Code != 204 {
			t.Fatal(w.Code)
		}
	}
	v := latest()
	if math.Abs(v.Lat-12.3456) > .00001 || math.Abs(v.Lng-120.1234) > .00001 || !v.ObservedAt.After(seed.ObservedAt) {
		t.Fatal("receipt order or heartbeat")
	}
	if p.Metrics.Pings.Load() != 38 || p.Metrics.Invalid.Load() == 0 {
		t.Fatal("metrics")
	}
	for _, suffix := range []string{":geo", ":seen"} {
		if p.Redis.ZCard(ctx, p.Namespace+suffix).Val() != 2 {
			t.Fatal("ping history retained")
		}
	}
}

func TestLOC1Nearby(t *testing.T) {
	s := setupShop(t)
	ctx := t.Context()
	p := s.Presence
	id1, id2 := s.Riders[0].ID, s.Riders[1].ID
	order := uuid.MustParse(s.place(t))
	near := riders.Point{Lat: 12, Lng: 120}
	record := func(id uuid.UUID, delta float64) {
		t.Helper()
		if err := p.Record(ctx, []riders.Ping{{Rider: id, Point: riders.Point{Lat: near.Lat + delta, Lng: near.Lng}}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...uuid.UUID) {
		t.Helper()
		got, err := p.Nearby(ctx, near, order, 1, 100)
		if err != nil || len(got) != len(want) {
			t.Fatalf("candidates %d want %d: %v", len(got), len(want), err)
		}
		for i, c := range got {
			if c.Rider != want[i] || c.DistanceKM > p.RadiusKM || i > 0 && got[i-1].DistanceKM > c.DistanceKM {
				t.Fatal("rank")
			}
		}
	}
	record(id1, .001)
	record(id2, .001)
	if id1.String() < id2.String() {
		check(id1, id2)
	} else {
		check(id2, id1)
	}
	record(id2, .009)
	check(id1, id2)
	p.RadiusKM = 1
	check(id1)
	p.RadiusKM = 1.01
	check(id1, id2)
	p.RadiusKM = 5
	s.sql(t, "UPDATE actors SET enabled=false WHERE id=$1", id1)
	check(id2)
	s.sql(t, "UPDATE actors SET enabled=true WHERE id=$1", id1)
	other := s.place(t)
	s.reserve(t, other)
	check(id2)
	s.assign(t, other)
	check(id2)
	s.sql(t, "INSERT INTO rider_slots(rider_id,slot_no) VALUES($1,2)", id1)
	check(id1, id2)
	s.sql(t, `INSERT INTO offers(order_id,rider_id,slot_no,search_round,state,issued_at,expires_at,closed_at)
 VALUES($1,$2,2,1,'EXPIRED',now()-interval '31s',now()-interval '1s',now())`, order, id1)
	check(id2)
	got, err := p.Nearby(ctx, near, order, 2, 1)
	if err != nil || len(got) != 1 || got[0].Rider != id1 {
		t.Fatal("round reset")
	}
	if p.Metrics.Searches.Load() < 9 || p.Metrics.SearchMicros.Load() == 0 {
		t.Fatal("search metrics")
	}
}

func TestLOC1DensePrefix(t *testing.T) {
	s := setupShop(t)
	p := s.Presence
	ctx := t.Context()
	a, err := s.Create(ctx, eval.Request{Riders: 40, Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	origin := riders.Point{Lat: 10, Lng: 120}
	var ids []uuid.UUID
	var pings []riders.Ping
	for _, r := range a.Riders {
		ids = append(ids, r.ID)
		pings = append(pings, riders.Ping{Rider: r.ID, Point: origin})
	}
	if err := p.Record(ctx, pings); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	order := uuid.New()
	got, err := p.Nearby(ctx, origin, order, 1, 1)
	if err != nil || len(got) != 1 || got[0].Rider != ids[0] {
		t.Fatal("incomplete distance tie")
	}
	s.sql(t, "UPDATE actors SET enabled=false WHERE id=ANY($1)", ids)
	if err := p.Record(ctx, []riders.Ping{{Rider: s.Riders[0].ID, Point: riders.Point{Lat: 10.01, Lng: 120}}}); err != nil {
		t.Fatal(err)
	}
	got, err = p.Nearby(ctx, origin, order, 1, 1)
	if err != nil || len(got) != 1 || got[0].Rider != s.Riders[0].ID {
		t.Fatal("eligible rider hidden behind prefix")
	}
}

func TestLOC2OfflineAndRecovery(t *testing.T) {
	s := setupShop(t)
	p := s.Presence
	ctx := t.Context()
	id := s.Riders[0].ID
	ids := []uuid.UUID{id}
	geo, seen := p.Namespace+":geo", p.Namespace+":seen"
	age := func(ms int64) {
		now, err := p.Redis.Time(ctx).Result()
		if err != nil {
			t.Fatal(err)
		}
		if err = p.Redis.ZAdd(ctx, seen, redis.Z{Member: id.String(), Score: float64(now.UnixMilli() - ms)}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	online := func(want bool) {
		t.Helper()
		m, err := p.Latest(ctx, ids)
		if err != nil || m[id].Current() != want {
			t.Fatalf("freshness want %v: %v", want, err)
		}
		list, err := p.Nearby(ctx, riders.Point{}, uuid.New(), 1, 10)
		if err != nil || slices.ContainsFunc(list, func(c riders.Candidate) bool { return c.Rider == id }) != want {
			t.Fatalf("search freshness want %v: %v", want, err)
		}
	}
	online(true)
	age(57000)
	online(true)
	age(60000)
	online(false)
	if n, err := p.Sweep(ctx); err != nil || n != 1 {
		t.Fatal("stale cleanup", n, err)
	}
	for _, key := range []string{geo, seen} {
		if p.Redis.ZScore(ctx, key, id.String()).Err() != redis.Nil {
			t.Fatal("stale member")
		}
	}
	ping := func() error { return p.Record(ctx, []riders.Ping{{Rider: id}}) }
	if err := ping(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{geo, seen} {
		if err := p.Redis.ZRem(ctx, key, id.String()).Err(); err != nil {
			t.Fatal(err)
		}
		online(false)
		if err := ping(); err != nil {
			t.Fatal(err)
		}
	}
	for range 10 {
		age(65000)
		done := make(chan error, 1)
		go func() { _, err := p.Sweep(ctx); done <- err }()
		if err := ping(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		online(true)
	}
	if err := p.Redis.Del(ctx, geo, seen).Err(); err != nil {
		t.Fatal(err)
	}
	online(false)
	if err := ping(); err != nil {
		t.Fatal(err)
	}
	online(true)
	if p.Metrics.Missing.Load() == 0 || p.Metrics.Offline.Load() == 0 || p.Metrics.Removed.Load() == 0 {
		t.Fatal("missing metrics")
	}
	if err := p.Redis.Set(ctx, seen, "fault", 0).Err(); err != nil {
		t.Fatal(err)
	}
	checkProblem(t, s.call(location(id), s.rider, `{"lat":10,"lng":10}`, ""), 503)
	if _, err := p.Nearby(ctx, riders.Point{}, uuid.New(), 1, 1); err == nil {
		t.Fatal("Redis error hidden")
	}
	if p.Metrics.RedisFailures.Load() < 2 {
		t.Fatal("failure counters")
	}
	s.assert(t, `SELECT count(*)=2 AND NOT EXISTS(SELECT FROM offers) FROM rider_slots`)
}

func TestLOC2BoundedSweep(t *testing.T) {
	s := setupShop(t)
	p := s.Presence
	ctx := t.Context()
	entries := make([]redis.Z, 300)
	for i := range entries {
		entries[i] = redis.Z{Member: uuid.NewString(), Score: 1}
	}
	for _, key := range []string{":geo", ":seen"} {
		if err := p.Redis.ZAdd(ctx, p.Namespace+key, entries...).Err(); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int64{256, 44, 0} {
		if n, err := p.Sweep(ctx); err != nil || n != want {
			t.Fatalf("removed %d want %d: %v", n, want, err)
		}
	}
}

func TestLOC2IngestionLoad(t *testing.T) {
	s := setupShop(t)
	a, err := s.Create(t.Context(), eval.Request{Riders: 100, Capacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	// No update to rider or actor state is necessary on the hot path.
	s.sql(t, `CREATE FUNCTION reject_ping_write() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'unexpected write'; END $$;
 CREATE TRIGGER no_rider_write BEFORE INSERT OR UPDATE OR DELETE ON riders FOR EACH STATEMENT EXECUTE FUNCTION reject_ping_write();
 CREATE TRIGGER no_actor_write BEFORE INSERT OR UPDATE OR DELETE ON actors FOR EACH STATEMENT EXECUTE FUNCTION reject_ping_write();`)
	const n = 300
	times := make([]time.Duration, n)
	start := time.Now()
	responses := burst(n, func(i int) *httptest.ResponseRecorder {
		time.Sleep(time.Until(start.Add(time.Duration(i) * 50 * time.Millisecond)))
		rider := a.Riders[i%100]
		body := fmt.Sprintf(`{"lat":12.97,"lng":%.6f}`, 77.59+float64(i)*.000001)
		before := time.Now()
		w := s.call(location(rider.ID), rider.Token, body, "")
		times[i] = time.Since(before)
		return w
	})
	elapsed := time.Since(start)
	for _, w := range responses {
		if w.Code != 204 {
			t.Fatalf("load ping %d", w.Code)
		}
	}
	for _, key := range []string{":geo", ":seen"} {
		if s.Presence.Redis.ZCard(t.Context(), s.Presence.Namespace+key).Val() != 102 {
			t.Fatal("unexpected cardinality")
		}
	}
	slices.Sort(times)
	t.Logf("LOC2 %d successful pings, %s elapsed, p50 %s p95 %s p99 %s", n, elapsed, times[149], times[284], times[296])
}
