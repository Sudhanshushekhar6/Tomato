package platform

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InTx may replay fn after a confirmed transaction abort. Keep external I/O
// outside fn. In particular, never retry a lost commit response here.
func InTx(ctx context.Context, db *pgxpool.Pool, fn func(pgx.Tx) error) error {
	for attempt := 0; ; attempt++ {
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '750ms'; SET LOCAL statement_timeout = '3s'"); err != nil {
				return err
			}
			return fn(tx)
		})
		var pg *pgconn.PgError
		if attempt >= 2 || !errors.As(err, &pg) || (pg.Code != "40P01" && pg.Code != "40001") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(10+rand.IntN(20<<attempt)) * time.Millisecond):
		}
	}
}

type Locks struct{ Orders, Riders, Offers, Outbox []uuid.UUID }

// LockRows acquires a complete lock set in protocol order. Callers must
// re-read predicates after waiting. The queries never lock joined rows.
func LockRows(ctx context.Context, tx pgx.Tx, set Locks) error {
	for _, group := range []struct {
		ids   []uuid.UUID
		query string
	}{
		{set.Orders, "SELECT id FROM orders WHERE id=ANY($1) ORDER BY id FOR UPDATE"},
		{set.Riders, "SELECT actor_id FROM riders WHERE actor_id=ANY($1) ORDER BY actor_id FOR UPDATE"},
		{set.Offers, "SELECT id FROM offers WHERE id=ANY($1) ORDER BY id FOR UPDATE"},
		{set.Outbox, "SELECT id FROM outbox WHERE id=ANY($1) ORDER BY id FOR UPDATE"},
	} {
		if len(group.ids) == 0 {
			continue
		}
		unique := make(map[uuid.UUID]bool, len(group.ids))
		for _, id := range group.ids {
			unique[id] = true
		}
		tag, err := tx.Exec(ctx, group.query, group.ids)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(unique)) {
			return pgx.ErrNoRows
		}
	}
	return nil
}
