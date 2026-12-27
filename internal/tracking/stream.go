package tracking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/google/uuid"
)

type stream struct {
	hub        *Hub
	ctx        context.Context
	key        scope
	w          http.ResponseWriter
	controller *http.ResponseController
}

func (h *Hub) Stream(ctx context.Context, w http.ResponseWriter, p auth.Principal, id uuid.UUID, cursor string) error {
	if err := p.Require(auth.Customer); err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(ctx, p.ExpiresAt)
	defer cancel()
	sub := &subscriber{cancel: cancel, notify: make(chan struct{}, 1)}
	k := scope{id, p.ID, p.Version}
	if !h.register(sub, k) {
		return context.Canceled
	}
	defer h.remove(sub)
	initial, stop := context.WithTimeout(ctx, 3*time.Second)
	current, err := h.reader.Read(initial, p, id)
	stop()
	if err != nil {
		return err
	}
	start := time.Now()
	m := &h.Metrics
	m.Active.Add(1)
	defer func() {
		m.Active.Add(-1)
		m.DurationMS.Add(time.Since(start).Milliseconds())
		h.log.Info("tracking totals", "active", m.Active.Load(), "duration_ms", m.DurationMS.Load(), "reconnects", m.Reconnects.Load(),
			"events", m.Events.Load(), "latency_ms", m.LatencyMS.Load(), "slow", m.Slow.Load(), "eta_failures", m.ETAFailures.Load())
	}()
	// Gin's Flush discards the transport error. Write through Gin for
	// accounting, but flush and set deadlines on the underlying net/http writer.
	transport := w
	if wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
		transport = wrapper.Unwrap()
	}
	st := stream{h, ctx, k, w, http.NewResponseController(transport)}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	if cursor != "" {
		m.Reconnects.Add(1)
		after, parseErr := strconv.ParseUint(cursor, 10, 63)
		if parseErr == nil && after > 0 && int64(after) < current.Version {
			if err := st.replay(int64(after), current.Version); err != nil {
				return err
			}
		}
	}
	if current.Reason == "UNAVAILABLE" {
		m.ETAFailures.Add(1)
	}
	if err := st.send("snapshot", current.Version, current.fresh(), time.Time{}); err != nil {
		return err
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for !current.Terminal() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-heartbeat.C:
			if err := st.write(": heartbeat\n\n"); err != nil {
				return err
			}
		case <-sub.notify:
			next := sub.take()
			if next.Version < current.Version {
				continue
			}
			if next.Version == current.Version {
				if !next.readAt.After(current.readAt) || sameSample(current, next) {
					continue
				}
				if err := st.send("location", 0, next.fresh().Update, next.sample.ObservedAt); err != nil {
					return err
				}
			} else {
				if err := st.replay(current.Version, next.Version-1); err != nil {
					return err
				}
				if err := st.send("order", next.Version, next.fresh(), next.Occurred); err != nil {
					return err
				}
			}
			current = next
		}
	}
	return nil
}

func sameSample(a, b Snapshot) bool {
	return a.second == b.second && a.via == b.via && a.Reason == b.Reason && a.sample.Point == b.sample.Point && a.sample.ObservedAt.Equal(b.sample.ObservedAt)
}

func (s Snapshot) fresh() Snapshot {
	if s.Rider != nil && !s.sample.Current() {
		s.Update = Update{Reason: "RIDER_OFFLINE"}
	}
	return s
}

func (s stream) replay(after, through int64) error {
	for after < through {
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		page, err := s.hub.reader.history(ctx, s.key, after, through)
		cancel()
		if err != nil {
			return err
		}
		// An unavailable cursor resets at the caller's authoritative frame.
		if len(page) == 0 {
			return nil
		}
		for _, e := range page {
			if e.Version != after+1 {
				return nil
			}
			if err := s.send("order", e.Version, e, e.Occurred); err != nil {
				return err
			}
			after = e.Version
		}
	}
	return nil
}

func (s stream) send(kind string, version int64, v any, at time.Time) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	prefix := ""
	if version > 0 {
		prefix = fmt.Sprintf("id: %d\n", version)
	}
	if err = s.write(fmt.Sprintf("%sevent: %s\ndata: %s\n\n", prefix, kind, data)); err != nil {
		return err
	}
	if !at.IsZero() {
		s.hub.Metrics.Events.Add(1)
		s.hub.Metrics.LatencyMS.Add(max(0, time.Since(at).Milliseconds()))
	}
	return nil
}

func (s stream) write(frame string) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	deadline, _ := s.ctx.Deadline()
	if bound := time.Now().Add(3 * time.Second); bound.Before(deadline) {
		deadline = bound
	}
	if err := s.controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	defer s.controller.SetWriteDeadline(time.Time{})
	if s.w.Header().Get("Content-Type") == "" {
		s.w.Header().Set("Content-Type", "text/event-stream")
	}
	_, err := s.w.Write([]byte(frame))
	if err == nil {
		err = s.controller.Flush()
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		s.hub.Metrics.Slow.Add(1)
	}
	return err
}
