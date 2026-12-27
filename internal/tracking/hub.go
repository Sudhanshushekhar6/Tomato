package tracking

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type Metrics struct {
	Active, Reconnects, Slow, DurationMS, Events, LatencyMS, ETAFailures atomic.Int64
}

// Bound long-lived subscriptions independently of per-principal request rates.
// This includes handshakes still waiting for their first authorized snapshot.
const maxSubscribers = 4096

type Hub struct {
	reader  Reader
	log     *slog.Logger
	Metrics Metrics
	mu      sync.Mutex
	stopped bool
	clients map[*subscriber]scope
}

func New(reader Reader, log *slog.Logger) *Hub {
	return &Hub{reader: reader, log: log, clients: make(map[*subscriber]scope)}
}

// A single replaceable value per reader. SQL stores the durable backlog.
// Bound the number of unconsumed version changes even during replay.
type subscriber struct {
	cancel  context.CancelFunc
	notify  chan struct{}
	mu      sync.Mutex
	latest  Snapshot
	changes int
}

func (s *subscriber) publish(next Snapshot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest.Version != next.Version {
		s.changes++
	}
	if s.changes > 8 {
		s.cancel()
		return false
	}
	s.latest = next
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return true
}

func (s *subscriber) take() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = 0
	return s.latest
}

func (h *Hub) register(sub *subscriber, k scope) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped || len(h.clients) >= maxSubscribers {
		return false
	}
	h.clients[sub] = k
	return true
}

func (h *Hub) remove(sub *subscriber) {
	h.mu.Lock()
	delete(h.clients, sub)
	h.mu.Unlock()
}

func (h *Hub) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.stopped = true
		for s := range h.clients {
			s.cancel()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.poll(ctx)
		}
	}
}

func (h *Hub) poll(ctx context.Context) {
	groups := make(map[scope][]*subscriber)
	var keys []scope
	h.mu.Lock()
	for sub, k := range h.clients {
		if groups[k] == nil {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], sub)
	}
	h.mu.Unlock()
	for batch := range slices.Chunk(keys, 256) {
		tick, cancel := context.WithTimeout(ctx, 3*time.Second)
		updates, err := h.reader.batch(tick, batch)
		cancel()
		if err != nil {
			h.log.Warn("tracking batch failed", "orders", len(batch))
		}
		for _, k := range batch {
			next, ok := updates[k]
			if next.Reason == "UNAVAILABLE" {
				h.Metrics.ETAFailures.Add(1)
			}
			for _, sub := range groups[k] {
				if err != nil || !ok {
					sub.cancel()
					continue
				}
				if !sub.publish(next) {
					h.Metrics.Slow.Add(1)
				}
			}
		}
	}
}
