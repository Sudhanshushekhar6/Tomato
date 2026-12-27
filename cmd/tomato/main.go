package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/httpapi"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/Sudhanshushekhar6/Tomato/internal/support"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, os.Args[1:]); err != nil {
		log.Error("application failed", "reason", err.Error())
		os.Exit(1)
	}
}

// Client diagnostics can contain endpoint details. Keep only the source.
type redisLog struct{ log *slog.Logger }

func (l redisLog) Printf(ctx context.Context, _ string, _ ...any) {
	l.log.WarnContext(ctx, "Redis client diagnostic")
}

func run(ctx context.Context, log *slog.Logger, args []string) error {
	migrate := len(args) == 1 && args[0] == "migrate"
	replay := len(args) == 2 && args[0] == "replay-match"
	admin := len(args) == 2 && args[0] == "admin-token"
	if len(args) > 0 && !migrate && !admin && !replay {
		return errors.New("usage: tomato [migrate | admin-token new | admin-token <admin-uuid> | replay-match <outbox-uuid>]")
	}
	cfg, err := platform.LoadConfig(migrate || admin || replay)
	if err != nil {
		return err
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg.Postgres)
	if err != nil {
		return errors.New("cannot create PostgreSQL pool")
	}
	defer db.Close()
	if migrate {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := platform.Migrate(ctx, db); err != nil {
			return errors.New("migration failed, check PostgreSQL access and schema history")
		}
		log.Info("migrations complete")
		return nil
	}
	if replay {
		id, err := uuid.Parse(args[1])
		if err != nil || id == uuid.Nil {
			return errors.New("invalid outbox UUID")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := dispatch.Replay(ctx, db, id); err != nil {
			return errors.New("cannot replay quarantined work")
		}
		log.Info("dispatch replay scheduled", "event_id", id)
		return nil
	}
	tokens, err := platform.LoadTokens()
	if err != nil {
		return err
	}
	if admin {
		var id uuid.UUID
		if args[1] != "new" {
			id, err = uuid.Parse(args[1])
			if err != nil || id == uuid.Nil {
				return errors.New("invalid admin UUID")
			}
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var token string
		err = platform.InTx(ctx, db, func(tx pgx.Tx) error {
			var issueErr error
			token, issueErr = tokens.AdminToken(ctx, tx, id)
			return issueErr
		})
		if err != nil {
			return errors.New("admin token issuance failed")
		}
		if _, err = fmt.Fprintln(os.Stdout, token); err != nil {
			return errors.New("admin output failed")
		}
		return nil
	}
	redis.SetLogger(redisLog{log})
	client := redis.NewClient(cfg.Redis)
	defer client.Close()
	stores := platform.Stores{DB: db, Redis: client}
	gin.SetMode(gin.ReleaseMode)
	presence := riders.Presence{DB: db, Redis: client, Namespace: "city", RadiusKM: cfg.SearchRadiusKM, Metrics: &riders.Metrics{}}
	maintenance, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); presence.Run(maintenance, log) }()
	defer func() { stop(); <-done }()
	worker := dispatch.New(presence, "dispatch:match", log)
	worker.ConfigureRouting(cfg.Batching, cfg.Surge, cfg.SpeedKMH)
	stopped := make(chan struct{})
	go func() { defer close(stopped); worker.Run(maintenance) }()
	defer func() { stop(); <-stopped }()
	reader := tracking.Reader{DB: db, Locations: presence, SpeedKMH: cfg.SpeedKMH}
	model, timeout, err := support.LoadModel()
	if err != nil {
		return err
	}
	assistant := &support.Service{Reader: reader, Model: model, Timeout: timeout, Log: log}
	hub := tracking.New(reader, log)
	tracked := make(chan struct{})
	go func() { defer close(tracked); hub.Run(maintenance) }()
	defer func() { stop(); <-tracked }()
	var fixtures *eval.Service
	if cfg.EvalEnabled {
		fixtures = &eval.Service{DB: db, Tokens: tokens, Presence: presence,
			MaxActors: cfg.MaxActors, MaxSlots: cfg.MaxSlots}
	}
	limits, err := httpapi.LoadLimits(client, presence.Namespace, log)
	if err != nil {
		return err
	}
	handler := httpapi.New(log, func(probe context.Context) bool {
		return ctx.Err() == nil && worker.Healthy() && stores.Ready(probe) && ctx.Err() == nil
	}, fixtures, httpapi.Services{Limits: limits, Support: assistant, Tracking: hub, Dispatch: worker, Presence: presence, DB: db, Tokens: tokens, WebhookSecret: cfg.WebhookSecret})
	srv := &http.Server{
		Addr: cfg.Address, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 32 << 10,
	}
	return serve(ctx, log, srv)
}

func serve(ctx context.Context, log *slog.Logger, srv *http.Server) error {
	done := make(chan error, 1)
	go func() {
		log.Info("starting HTTP server", "address", srv.Addr)
		done <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		log.Info("draining HTTP requests")
	case <-done:
		return errors.New("HTTP server stopped unexpectedly, check listen address")
	}
	drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(drain); err != nil {
		_ = srv.Close()
		return errors.New("HTTP drain failed")
	}
	<-done
	log.Info("HTTP server stopped")
	return nil
}
