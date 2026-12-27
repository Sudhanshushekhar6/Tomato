package platform

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate applies the missing suffix of the ordered SQL files atomically.
func Migrate(ctx context.Context, db *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// Serialize concurrent startup jobs before even creating the ledger.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('tomato.migrations'))"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
			return err
		}
		pending, err := pendingMigrations(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range pending {
			sql, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("apply %s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ($1)", name); err != nil {
				return err
			}
		}
		return nil
	})
}

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func pendingMigrations(ctx context.Context, db querier) ([]string, error) {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, "SELECT name FROM schema_migrations ORDER BY name COLLATE \"C\"")
	if err != nil {
		return nil, err
	}
	applied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(applied) > len(files) || !slices.Equal(applied, files[:len(applied)]) {
		return nil, fmt.Errorf("unexpected migration history")
	}
	return files[len(applied):], nil
}
