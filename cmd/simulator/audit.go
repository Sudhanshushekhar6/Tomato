package main

import (
	"context"
	_ "embed"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type counts struct{ Created, Assigned, Delivered int }
type percentiles struct{ P50, P95, P99 float64 }
type report struct {
	Config                                                                       config
	Window, Final                                                                counts
	Pending, Requests, Failures, Ignored, OfflineRiders, Tracked, StreamsStarted int
	ElapsedMS                                                                    int64
	LatencyMS                                                                    map[string]percentiles
	Errors, Violations                                                           map[string]int
	Audits, MaxOutstanding, MaxLockWaiters, ActiveHolds, Expired                 int
	OldestDueMS                                                                  int64
	dbStart                                                                      time.Time
}

func quantiles(values []float64) percentiles {
	if len(values) == 0 {
		return percentiles{}
	}
	slices.Sort(values)
	p := func(q float64) float64 { return math.Round(values[int(math.Ceil(q*float64(len(values))))-1]*100) / 100 }
	return percentiles{p(.50), p(.95), p(.99)}
}

// All calls occur under d.mu, or after workers have drained.
func (d *driver) observe(key string, v time.Duration) {
	if len(d.samples[key]) < 1000000 {
		d.samples[key] = append(d.samples[key], float64(v)/1e6)
	}
}

func openAudit(ctx context.Context, raw string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(raw)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.RuntimeParams["statement_timeout"] = "5000"
	cfg.ConnectTimeout = 5 * time.Second
	return pgx.ConnectConfig(ctx, cfg)
}

//go:embed audit.sql
var checks string

func (d *driver) audit(ctx context.Context, db *pgx.Conn, final bool) {
	customers := make([]uuid.UUID, len(d.Response.Customers))
	for i, c := range d.Response.Customers {
		customers[i] = c.ID
	}
	var backlog, waiting, holds, expired int
	var lag int64
	var issues map[string]int
	err := db.QueryRow(ctx, checks, customers).Scan(&issues, &backlog, &lag, &waiting, &holds, &expired)
	if err != nil {
		label := "audit query"
		var state interface{ SQLState() string }
		if errors.As(err, &state) {
			label += " " + state.SQLState()
		} else if ctx.Err() != nil {
			label += " context"
		}
		d.problem(label)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Audits++
	d.MaxOutstanding = max(d.MaxOutstanding, backlog)
	d.OldestDueMS = max(d.OldestDueMS, lag)
	d.MaxLockWaiters = max(d.MaxLockWaiters, waiting)
	d.ActiveHolds, d.Expired = holds, expired
	for k, n := range issues {
		d.Violations[k] = max(n, d.Violations[k])
	}
	if !final {
		return
	}
	if backlog != 0 || holds != 0 {
		d.Violations["undrained"] = backlog + holds
	}
	rows, err := db.Query(ctx, `SELECT o.id::text,o.created_at,o.delivered_at,e.version,e.kind,e.occurred_at,
 (SELECT min(issued_at) FROM offers WHERE order_id=o.id),
 (SELECT accepted_at FROM offers WHERE order_id=o.id AND accepted_at IS NOT NULL),
 (SELECT rider_id::text FROM offers WHERE order_id=o.id AND accepted_at IS NOT NULL)
 FROM orders o JOIN order_events e ON e.order_id=o.id WHERE o.customer_id=ANY($1)
 ORDER BY o.id,e.version`, customers)
	if err != nil {
		d.Errors["history"]++
		return
	}
	defer rows.Close()
	var window, total counts
	cutoff := d.dbStart.Add(d.Duration)
	for rows.Next() {
		var id, kind string
		var v int
		var at, created time.Time
		var delivered, issued, accepted *time.Time
		var rider *string
		if rows.Scan(&id, &created, &delivered, &v, &kind, &at, &issued, &accepted, &rider) != nil {
			d.Errors["history decode"]++
			return
		}
		if v == 1 {
			total.Created++
			if !created.After(cutoff) {
				window.Created++
			}
			if !d.known[id] {
				d.Violations["unknown order"]++
			}
			if accepted != nil {
				total.Assigned++
				if !accepted.After(cutoff) {
					window.Assigned++
				}
				if rider == nil || *rider != d.assigned[id] {
					d.Violations["rider mismatch"]++
				}
			}
			if delivered != nil {
				total.Delivered++
				if !delivered.After(cutoff) {
					window.Delivered++
				}
			}
		}
		if kind == "READY" {
			if issued != nil {
				d.observe("offer", issued.Sub(at))
			}
			if accepted != nil {
				d.observe("assignment", accepted.Sub(at))
			}
		}
		if received, ok := d.received[event{id, v}]; ok {
			d.observe("sse", d.dbStart.Add(received.Sub(d.start)).Sub(at))
		}
	}
	if rows.Err() != nil {
		d.Errors["history read"]++
	}
	if d.Final != total {
		d.Violations["HTTP and SQL totals differ"]++
	}
	d.Window = window
}
