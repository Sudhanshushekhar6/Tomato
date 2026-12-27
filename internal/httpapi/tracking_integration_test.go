//go:build integration

package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/google/uuid"
)

func replica(t *testing.T, s *shop) (string, *tracking.Hub) {
	log := slog.New(slog.DiscardHandler)
	h := tracking.New(tracking.Reader{DB: s.DB, Locations: s.Presence, SpeedKMH: 20}, log)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); h.Run(ctx) }()
	server := httptest.NewServer(New(log, nil, nil, Services{DB: s.DB, Tokens: s.Tokens, Tracking: h}))
	t.Cleanup(func() { stop(); <-done; server.Close() })
	return server.URL, h
}

type feed struct {
	io.ReadCloser
	reader *bufio.Reader
}

func trackPath(id string) string { return createPath + "/" + id + "/track" }
func openFeed(ctx context.Context, url, id, token, cursor string) (*feed, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url+trackPath(id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Accel-Buffering") != "no" {
		res.Body.Close()
		return nil, io.ErrUnexpectedEOF
	}
	return &feed{res.Body, bufio.NewReader(res.Body)}, nil
}
func connect(t *testing.T, url, id, token, cursor string) *feed {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	f, err := openFeed(ctx, url, id, token, cursor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func (f *feed) next() (string, int, tracking.Snapshot, error) {
	var name string
	var version int
	var v tracking.Snapshot
	for {
		line, err := f.reader.ReadString('\n')
		if err != nil {
			return "", 0, v, err
		}
		line = strings.TrimSpace(line)
		if line == "" && name != "" {
			return name, version, v, nil
		}
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "id":
			version, err = strconv.Atoi(value)
		case "event":
			name = value
		case "data":
			err = json.Unmarshal([]byte(value), &v)
		}
		if err != nil {
			return "", 0, v, err
		}
	}
}
func (f *feed) expect(t *testing.T, name string, version int, kind string) tracking.Snapshot {
	t.Helper()
	n, id, v, err := f.next()
	if err != nil || n != name || id != version || v.Kind != kind || id != 0 && (v.Total != 100 || v.ID == uuid.Nil || v.Status == "") {
		t.Fatalf("expected %s %d %s, got %s %d %s %v", name, version, kind, n, id, v.Kind, err)
	}
	return v
}
func (f *feed) closed(t *testing.T) {
	t.Helper()
	if _, _, _, err := f.next(); err != io.EOF {
		t.Fatalf("expected close, got %v", err)
	}
}

func TestSSE1Replicas(t *testing.T) {
	s := setupShop(t)
	s.workers(t)
	a, _ := replica(t, s)
	b, h := replica(t, s)
	id := s.place(t)
	for token, code := range map[string]int{"": 401, s.rider: 403, s.kitchen: 403, s.admin: 403, s.Customers[1].Token: 404} {
		checkProblem(t, s.call(trackPath(id), token, "", ""), code)
	}
	r := s.Riders[0]
	ping := func(body string) {
		if s.call(location(r.ID), r.Token, body, "").Code != 204 {
			t.Fatal("ping")
		}
	}
	ping(`{"lat":0,"lng":0}`)
	clients := []*feed{connect(t, a, id, s.customer, ""), connect(t, b, id, s.customer, "")}
	for _, f := range clients {
		v := f.expect(t, "snapshot", 1, "PLACED")
		if v.ID.String() != id || v.Reason != "UNASSIGNED" || v.ETA != nil {
			t.Fatal("snapshot")
		}
	}
	if s.pay(payment(id, id)).Code != 200 {
		t.Fatal("pay")
	}
	requireOrder(t, s.change(id, s.kitchen, acceptOrder), 200, "ACCEPTED")
	requireOrder(t, s.change(id, s.kitchen, readyOrder), 200, "READY")
	requireOrder(t, s.call(acceptPath(r, s.waitOffer(t, r, id)), r.Token, "", ""), 200, "READY")
	for _, f := range clients {
		for i, kind := range []string{"PAID", "ACCEPTED", "READY", "ASSIGNED"} {
			v := f.expect(t, "order", i+2, kind)
			if i == 3 && (!v.Assigned || v.Rider == nil || !v.Rider.Fresh || v.ETA == nil) {
				t.Fatal("assignment")
			}
		}
	}
	ping(`{"lat":0.1,"lng":0}`)
	for _, f := range clients {
		v := f.expect(t, "location", 0, "")
		if v.Rider == nil || v.Rider.Lat < .099 || v.ETA == nil || v.Reason != "ESTIMATED" {
			t.Fatal("movement")
		}
	}
	clients[0].Close()
	resumed := connect(t, b, id, s.customer, "3")
	resumed.expect(t, "order", 4, "READY")
	resumed.expect(t, "order", 5, "ASSIGNED")
	if v := resumed.expect(t, "snapshot", 5, "ASSIGNED"); v.Rider == nil || v.Rider.Lat < .099 {
		t.Fatal("sample reset")
	}
	clients[0] = resumed
	if err := s.Presence.Redis.ZRem(t.Context(), s.Presence.Namespace+":seen", r.ID.String()).Err(); err != nil {
		t.Fatal(err)
	}
	for _, f := range clients {
		v := f.expect(t, "location", 0, "")
		if v.Reason != "RIDER_OFFLINE" || v.ETA != nil || v.Rider != nil {
			t.Fatal("offline")
		}
	}
	ping(`{"lat":0,"lng":0}`)
	for _, f := range clients {
		f.expect(t, "location", 0, "")
	}
	requireOrder(t, s.change(id, r.Token, pickup), 200, "PICKED_UP")
	requireOrder(t, s.change(id, r.Token, deliver), 200, "DELIVERED")
	for _, f := range clients {
		f.expect(t, "order", 6, "PICKED_UP")
		v := f.expect(t, "order", 7, "DELIVERED")
		if v.Assigned || v.Rider != nil || v.ETA == nil || v.Reason != "DELIVERED" {
			t.Fatal("release")
		}
		f.closed(t)
	}
	for _, cursor := range []string{"7", "900", "bad", "0"} {
		f := connect(t, b, id, s.customer, cursor)
		f.expect(t, "snapshot", 7, "DELIVERED")
		f.closed(t)
	}
	if h.Metrics.Active.Load() != 0 || h.Metrics.Reconnects.Load() != 5 {
		t.Fatal("cleanup")
	}
}

func TestSSE2Recovery(t *testing.T) {
	s := setupShop(t)
	s.workers(t)
	a, h := replica(t, s)
	r := s.Riders[0]
	if s.call(location(r.ID), r.Token, `{"lat":0,"lng":0}`, "").Code != 204 {
		t.Fatal("ping")
	}
	id := s.ready(t)
	requireOrder(t, s.call(acceptPath(r, s.waitOffer(t, r, id)), r.Token, "", ""), 200, "READY")
	f := connect(t, a, id, s.customer, "")
	f.expect(t, "snapshot", 5, "ASSIGNED")
	ctx := t.Context()
	key := s.Presence.Namespace + ":geo"
	redis := s.Presence.Redis
	if err := redis.Rename(ctx, key, key+":saved").Err(); err != nil {
		t.Fatal(err)
	}
	if err := redis.Set(ctx, key, "wrong-type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if v := f.expect(t, "location", 0, ""); v.Reason != "UNAVAILABLE" || v.Rider != nil || v.ETA != nil {
		t.Fatal("redis failure")
	}
	if err := redis.Rename(ctx, key+":saved", key).Err(); err != nil {
		t.Fatal(err)
	}
	if v := f.expect(t, "location", 0, ""); v.Rider == nil {
		t.Fatal("recovery")
	}
	s.sql(t, "ALTER TABLE order_events RENAME TO unavailable_history")
	f.closed(t)
	s.sql(t, "ALTER TABLE unavailable_history RENAME TO order_events")
	f = connect(t, a, id, s.customer, "5")
	f.expect(t, "snapshot", 5, "ASSIGNED")
	s.sql(t, "UPDATE actors SET token_version=token_version+1 WHERE id=$1", s.Customers[0].ID)
	f.closed(t)
	if h.Metrics.Active.Load() != 0 || h.Metrics.ETAFailures.Load() == 0 {
		t.Fatal("metrics")
	}
}

func TestSSE2Disconnect(t *testing.T) {
	s := setupShop(t)
	a, h := replica(t, s)
	id := s.place(t)
	f := connect(t, a, id, s.customer, "")
	f.Close()
	p, err := s.Tokens.Authenticate(t.Context(), s.DB, s.customer)
	if err != nil {
		t.Fatal(err)
	}
	p.ExpiresAt = time.Now().Add(300 * time.Millisecond)
	rec := httptest.NewRecorder()
	if err = h.Stream(t.Context(), rec, p, uuid.MustParse(id), ""); err != context.DeadlineExceeded || !strings.Contains(rec.Body.String(), "event: snapshot") {
		t.Fatalf("credential expiry %v", err)
	}
	if h.Metrics.Active.Load() != 0 {
		t.Fatal("leak")
	}
	f = connect(t, a, id, s.customer, "")
	requireOrder(t, s.change(id, s.customer, cancelOrder), 200, "CANCELLED")
	f.expect(t, "snapshot", 1, "PLACED")
	if v := f.expect(t, "order", 2, "CANCELLED"); v.Rider != nil || v.ETA != nil {
		t.Fatal("cancelled")
	}
	f.closed(t)
}

// Hold the initial flush while a later version reaches the hub. Replay must
// fill a multi-page gap before the live terminal notification.
type heldSnapshot struct {
	*httptest.ResponseRecorder
	started, release chan struct{}
}

func (w *heldSnapshot) Flush() {
	if w.started != nil {
		close(w.started)
		w.started = nil
		<-w.release
	}
	w.ResponseRecorder.Flush()
}

func TestSSE1InitialRace(t *testing.T) {
	s := setupShop(t)
	_, h := replica(t, s)
	id := s.place(t)
	p, err := s.Tokens.Authenticate(t.Context(), s.DB, s.customer)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	started, release := make(chan struct{}), make(chan struct{})
	w := &heldSnapshot{httptest.NewRecorder(), started, release}
	done := make(chan error, 1)
	go func() { done <- h.Stream(ctx, w, p, uuid.MustParse(id), "") }()
	select {
	case <-started:
	case <-ctx.Done():
		close(release)
		t.Fatal("initial write did not start")
	}
	func() {
		defer close(release)
		s.sql(t, `WITH changed AS (UPDATE orders SET version=70 WHERE id=$1 RETURNING id,status)
 INSERT INTO order_events(order_id,version,kind,status,payload)
 SELECT id,n,'TEST',status,'{}' FROM changed CROSS JOIN generate_series(2,70) n`, id)
		requireOrder(t, s.change(id, s.customer, cancelOrder), 200, "CANCELLED")
		// Allow at least one poll while the first frame is blocked.
		time.Sleep(1200 * time.Millisecond)
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f := feed{reader: bufio.NewReader(w.Body)}
	f.expect(t, "snapshot", 1, "PLACED")
	for n := 2; n <= 70; n++ {
		f.expect(t, "order", n, "TEST")
	}
	f.expect(t, "order", 71, "CANCELLED")
	f.closed(t)
}
