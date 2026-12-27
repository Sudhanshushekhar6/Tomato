package platform

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type Stores struct {
	DB    *pgxpool.Pool
	Redis *redis.Client
}

// Ready also verifies SQL connectivity by reading the migration ledger.
func (s Stores) Ready(ctx context.Context) bool {
	pending, err := pendingMigrations(ctx, s.DB)
	return err == nil && len(pending) == 0 && s.Redis.Ping(ctx).Err() == nil
}
