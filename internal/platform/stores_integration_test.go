//go:build integration

package platform

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func TestBaselineAndReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg, err := LoadConfig(false)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, cfg.Postgres.ConnConfig)
	if err != nil {
		t.Fatal("cannot connect to PostgreSQL")
	}
	defer admin.Close(context.Background())
	schema := "test_" + rand.Text()
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	cfg.Postgres.ConnConfig.RuntimeParams["search_path"] = quoted
	cfg.Postgres.MaxConns = 1
	db, err := pgxpool.NewWithConfig(ctx, cfg.Postgres)
	if err != nil {
		t.Fatal("cannot create test pool")
	}
	defer db.Close()
	client := redis.NewClient(cfg.Redis)
	defer client.Close()
	s := Stores{DB: db, Redis: client}
	if s.Ready(ctx) {
		t.Fatal("unmigrated database was ready")
	}
	for range 2 {
		if err := Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
		if !s.Ready(ctx) {
			t.Fatal("expected migrated PostgreSQL and Redis to be ready")
		}
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&count); err != nil || count != 4 {
		t.Fatalf("migration count %d: %v", count, err)
	}
	conn, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	probe, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	ready := s.Ready(probe)
	conn.Release()
	stop()
	if ready || !s.Ready(ctx) {
		t.Fatal("readiness did not track pool exhaustion and recovery")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if s.Ready(ctx) {
		t.Error("ready with closed Redis")
	}
}
