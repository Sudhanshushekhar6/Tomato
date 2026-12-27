package support

import (
	"context"
	"errors"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The only tool parameters are bound by the authenticated HTTP request.
// No model-supplied string reaches SQL or the location reader.
type boundTools struct {
	service  *Service
	customer auth.Principal
	order    uuid.UUID
}

type evidence struct {
	stageAge                           time.Duration
	assignedAt                         *time.Time
	paid, exhausted, expired, repeated bool
}

func (b boundTools) snapshot(ctx context.Context) (tracking.Snapshot, error) {
	b.service.Metrics.Tools.Add(1)
	return b.service.Reader.Read(ctx, b.customer, b.order)
}

func (b boundTools) delay(ctx context.Context, version int64) (evidence, error) {
	b.service.Metrics.Tools.Add(1)
	p := b.customer
	if err := p.Require(auth.Customer); err != nil {
		return evidence{}, err
	}
	var e evidence
	var age float64
	err := b.service.Reader.DB.QueryRow(ctx, `SELECT
 extract(epoch FROM statement_timestamp()-greatest(o.status_since,
   CASE WHEN o.status='PLACED' THEN pay.received_at END))::float8,
 pay.order_id IS NOT NULL, o.empty_searches>0,
 coalesce((SELECT f.state='EXPIRED' OR (f.state='PENDING' AND f.expires_at<=statement_timestamp())
   FROM offers f WHERE f.order_id=o.id ORDER BY f.issued_at DESC,f.id DESC LIMIT 1),false),
 EXISTS(SELECT FROM offers f WHERE f.order_id=o.id AND f.state='EXPIRED' OFFSET 1),
 (SELECT occurred_at FROM order_events e WHERE e.order_id=o.id AND e.kind='ASSIGNED' AND e.version<=o.version ORDER BY e.version DESC LIMIT 1)
 FROM orders o JOIN actors a ON a.id=o.customer_id
 JOIN order_events history ON history.order_id=o.id AND history.version=o.version AND history.status=o.status
 LEFT JOIN payments pay ON pay.order_id=o.id
 WHERE o.id=$1 AND o.customer_id=$2 AND a.enabled AND a.token_version=$3 AND o.version=$4`,
		b.order, p.ID, p.Version, version).Scan(&age, &e.paid, &e.exhausted, &e.expired, &e.repeated, &e.assignedAt)
	if !time.Now().Before(p.ExpiresAt) {
		return evidence{}, auth.ErrUnauthorized
	}
	e.stageAge = time.Duration(age * float64(time.Second))
	return e, err
}

// If the lifecycle changed between tools, discard both results and retry once.
func (b boundTools) read(ctx context.Context, why bool) (tracking.Snapshot, evidence, error) {
	for range 2 {
		s, err := b.snapshot(ctx)
		if err != nil || !why {
			return s, evidence{}, err
		}
		e, err := b.delay(ctx, s.Version)
		if !errors.Is(err, pgx.ErrNoRows) {
			return s, e, err
		}
	}
	return tracking.Snapshot{}, evidence{}, pgx.ErrNoRows
}

func classify(s tracking.Snapshot, e evidence) string {
	switch {
	case s.Terminal():
		return ""
	case s.Status == "PLACED" && !e.paid:
		return "PAYMENT_PENDING"
	case s.Status == "PLACED" && e.stageAge > 5*time.Minute:
		return "RESTAURANT_WAIT"
	case s.Status == "ACCEPTED" && e.stageAge > 15*time.Minute:
		return "PREPARATION"
	case s.Status == "READY" && !s.Assigned && e.exhausted:
		return "NO_RIDER"
	case s.Status == "READY" && !s.Assigned && e.expired:
		return "OFFER_TIMEOUT"
	case s.Assigned && s.Reason == "RIDER_OFFLINE":
		return "RIDER_OFFLINE"
	case s.Status == "PICKED_UP" && e.stageAge > 30*time.Minute:
		return "IN_TRANSIT_DELAY"
	default:
		return "UNKNOWN"
	}
}
