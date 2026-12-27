package dispatch

import (
	"context"
	"errors"

	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A dead current generation is an explicit operator hold. It may only be
// replaced by an intentional replay of that exact generation.
const stranded = eligible + ` AND NOT EXISTS(SELECT FROM outbox b WHERE b.order_id=o.id
 AND b.generation=o.dispatch_generation AND b.consumed_at IS NULL)`

func (s *Service) reconcile(ctx context.Context) error {
	rows, err := s.db.Query(ctx, "SELECT o.id FROM orders o WHERE "+stranded+" ORDER BY o.status_since,o.id LIMIT 64")
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		var repaired bool
		err = platform.InTx(ctx, s.db, func(tx pgx.Tx) error {
			repaired = false
			tag, err := tx.Exec(ctx, "SELECT id FROM orders WHERE id=$1 FOR UPDATE SKIP LOCKED", id)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT "+stranded+" FROM orders o WHERE id=$1", id).Scan(&repaired); err != nil {
				return err
			}
			if !repaired {
				return nil
			}
			return schedule(ctx, tx, id, uuid.NewString(), 0)
		})
		if err != nil {
			return err
		}
		if repaired {
			s.metrics.Repairs.Add(1)
			s.log.Warn("dispatch work repaired", "order_id", id)
		}
	}
	return nil
}

func Replay(ctx context.Context, db *pgxpool.Pool, dead uuid.UUID) error {
	return platform.InTx(ctx, db, func(tx pgx.Tx) error {
		var order uuid.UUID
		err := tx.QueryRow(ctx, `SELECT o.id FROM orders o JOIN outbox b ON b.order_id=o.id
 WHERE b.id=$1 AND b.dead_at IS NOT NULL FOR UPDATE OF o`, dead).Scan(&order)
		if err != nil {
			return err
		}
		var valid bool
		err = tx.QueryRow(ctx, "SELECT "+eligible+` AND EXISTS(SELECT FROM outbox b WHERE b.id=$2
 AND b.dead_at IS NOT NULL AND b.generation=o.dispatch_generation) FROM orders o WHERE o.id=$1`, order, dead).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return errors.New("ineligible replay")
		}
		return schedule(ctx, tx, order, dead.String(), 0)
	})
}
