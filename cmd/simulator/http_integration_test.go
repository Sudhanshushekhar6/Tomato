//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/httpapi"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/Sudhanshushekhar6/Tomato/internal/teststore"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
)

func TestSIM1HTTP(t *testing.T) {
	t.Setenv("SIM_DATABASE_URL", "")
	stores, ns := teststore.Open(t)
	if err := platform.Migrate(t.Context(), stores.DB); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewTokens(rand.Text()+rand.Text(), "sim", "api")
	if err != nil {
		t.Fatal(err)
	}
	p := riders.Presence{DB: stores.DB, Redis: stores.Redis, Namespace: ns, RadiusKM: 5}
	log := slog.New(slog.DiscardHandler)
	worker := dispatch.New(p, ns+":match", log)
	hub := tracking.New(tracking.Reader{DB: stores.DB, Locations: p, SpeedKMH: 20}, log)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { worker.Run(ctx) })
	wg.Go(func() { hub.Run(ctx) })
	defer func() { cancel(); wg.Wait() }()
	fixtures := &eval.Service{DB: stores.DB, Presence: p, Tokens: tokens, MaxActors: 100, MaxSlots: 100}
	server := httptest.NewServer(httpapi.New(log, stores.Ready, fixtures, httpapi.Services{DB: stores.DB, Presence: p, Tokens: tokens, Tracking: hub, Dispatch: worker, WebhookSecret: []byte(os.Getenv("PAYMENT_WEBHOOK_SECRET"))}))
	defer server.Close()
	c := config{Base: server.URL, Seed: 42, Customers: 2, Restaurants: 1, Riders: 4, Capacity: 2, Orders: 4, Timeout: 5 * time.Second, Drain: 15 * time.Second, Duration: time.Second, Sample: 1, Tracking: 4, Ping: time.Second, Poll: 200 * time.Millisecond, Accept: 1, Duplicate: true}
	r, ok := run(ctx, c)
	if !ok || r.Tracked != 4 || r.Final.Delivered != 4 || r.Audits != 0 {
		t.Fatalf("failed workflow %v %v", r.Errors, r.Violations)
	}
}
