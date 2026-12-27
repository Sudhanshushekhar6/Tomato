//go:build integration

// Package teststore allocates an isolated PostgreSQL schema and Redis namespace.
package teststore

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func Open(t *testing.T) (platform.Stores, string) {
	t.Helper()
	ctx := t.Context()
	cfg, err := platform.LoadConfig(false)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, cfg.Postgres.ConnConfig)
	if err != nil {
		t.Fatal("cannot connect to PostgreSQL")
	}
	name := "test_" + rand.Text()
	schema := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		defer admin.Close(ctx)
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.Postgres.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, cfg.Postgres)
	if err != nil {
		t.Fatal("cannot create test pool")
	}
	t.Cleanup(db.Close)
	client := redis.NewClient(cfg.Redis)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		defer client.Close()
		if err := client.Del(ctx, name+":geo", name+":seen", name+":match").Err(); err != nil {
			t.Error("Redis cleanup failed")
		}
	})
	return platform.Stores{DB: db, Redis: client}, name
}
