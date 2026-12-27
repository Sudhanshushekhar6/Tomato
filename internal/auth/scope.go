package auth

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (p Principal) Require(roles ...Role) error {
	if !p.valid() {
		return ErrUnauthorized
	}
	if !slices.Contains(roles, p.Role) {
		return ErrForbidden
	}
	return nil
}

func (p Principal) CheckRider(id uuid.UUID) error {
	if err := p.Require(Rider); err != nil {
		return err
	}
	if p.ID != id {
		return ErrNotFound
	}
	return nil
}

func (p Principal) CheckOffer(ctx context.Context, db Querier, rider, offer uuid.UUID) error {
	if err := p.CheckRider(rider); err != nil {
		return err
	}
	return visible(db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM offers WHERE id=$1 AND rider_id=$2)", offer, p.ID))
}

// CheckOrder implements order read scope. Customer-only operations must
// additionally Require(Customer). Pass the locked transaction for mutations.
func (p Principal) CheckOrder(ctx context.Context, db Querier, order uuid.UUID) error {
	if err := p.Require(Customer, Restaurant, Rider, Admin); err != nil {
		return err
	}
	return visible(db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM orders o WHERE "+OrderScope+")", order, p.Role, p.ID))
}

// OrderScope uses alias o and parameters order ID, role and principal ID.
const OrderScope = `o.id=$1 AND (
 ($2='customer' AND o.customer_id=$3) OR
 ($2='restaurant' AND o.restaurant_id=$3) OR
 ($2='rider' AND EXISTS(SELECT FROM offers WHERE order_id=o.id AND rider_id=$3 AND state='ASSIGNED')) OR
 $2='admin')`

// Revalidate pins the enabled actor version until the mutation commits.
func (p Principal) Revalidate(ctx context.Context, tx pgx.Tx) error {
	var id uuid.UUID
	err := tx.QueryRow(ctx, "SELECT id FROM actors WHERE id=$1 AND role=$2 AND enabled AND token_version=$3 FOR SHARE", p.ID, p.Role, p.Version).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || !time.Now().Before(p.ExpiresAt) {
		return ErrUnauthorized
	}
	return err
}

func visible(row pgx.Row) error {
	var ok bool
	if err := row.Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}
