package tracking

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
)

func TestETA1(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 13, 0, time.UTC)
	a, b, c := riders.Point{}, riders.Point{Lng: .01}, riders.Point{Lng: .02}
	for _, tc := range []struct {
		from    riders.Point
		picked  bool
		speed   float64
		minutes int
	}{
		{a, false, 20, 11}, {b, false, 20, 7}, {c, false, 20, 11}, {b, true, 20, 5}, {c, true, 20, 0}, {a, true, 40, 5},
	} {
		if got := arrival(now, tc.from, b, c, tc.picked, tc.speed); !got.Equal(now.Add(time.Duration(tc.minutes) * time.Minute)) {
			t.Errorf("got %v", got)
		}
	}
	s := Snapshot{}
	for _, tc := range []struct {
		status                string
		assigned, unavailable bool
		reason                string
	}{
		{"READY", false, false, "UNASSIGNED"}, {"READY", true, false, "RIDER_OFFLINE"}, {"PICKED_UP", true, true, "UNAVAILABLE"}, {"CANCELLED", false, false, "CANCELLED"}, {"DELIVERED", false, false, "DELIVERED"},
	} {
		s.Status, s.Assigned, s.delivered = tc.status, tc.assigned, &now
		s.estimate(now, 20, tc.unavailable)
		if s.Reason != tc.reason || s.Rider != nil || (s.ETA != nil) != (tc.status == "DELIVERED") || s.ETA != nil && !s.ETA.Equal(now) {
			t.Error(tc.reason)
		}
	}
}

func TestSSE2SlowSubscriber(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := subscriber{notify: make(chan struct{}, 1), cancel: cancel}
	for i := range 10000 {
		if !s.publish(Snapshot{Event: Event{Version: 1, Total: int64(i)}}) {
			t.Fatal("location backlog")
		}
	}
	if len(s.notify) != 1 || s.take().Total != 9999 {
		t.Fatal("coalescing")
	}
	for i := range 9 {
		s.publish(Snapshot{Event: Event{Version: int64(i + 2)}})
	}
	if ctx.Err() == nil {
		t.Fatal("durable backlog retained")
	}
}

type blockedWriter struct{ net.Conn }

func (blockedWriter) Header() http.Header { return make(http.Header) }
func (blockedWriter) WriteHeader(int)     {}
func (blockedWriter) Flush()              {}

func TestSSE2BlockedWrite(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	w := blockedWriter{server}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	s := stream{ctx: ctx, w: w, controller: http.NewResponseController(w), hub: &Hub{}}
	if err := s.write("data: blocked\n\n"); !errors.Is(err, os.ErrDeadlineExceeded) || s.hub.Metrics.Slow.Load() != 1 {
		t.Fatal("slow client did not time out")
	}
}

func TestSSE2Admission(t *testing.T) {
	h := New(Reader{}, nil)
	var sub *subscriber
	for range maxSubscribers {
		sub = &subscriber{}
		if !h.register(sub, scope{}) {
			t.Fatal("unexpected rejection")
		}
	}
	if h.register(&subscriber{}, scope{}) {
		t.Fatal("subscription limit exceeded")
	}
	h.remove(sub)
	if !h.register(&subscriber{}, scope{}) {
		t.Fatal("disconnect did not free capacity")
	}
}
