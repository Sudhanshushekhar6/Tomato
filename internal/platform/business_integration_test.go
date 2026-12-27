//go:build integration

package platform_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/teststore"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDB1Upgrade(t *testing.T) {
	stores, _ := teststore.Open(t)
	ctx := t.Context()
	db := stores.DB
	_, err := db.Exec(ctx, `CREATE TABLE schema_migrations(name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now());
 INSERT INTO schema_migrations(name) VALUES ('migrations/001_baseline.sql')`)
	if err != nil {
		t.Fatal(err)
	}
	if stores.Ready(ctx) {
		t.Fatal("baseline passed P1 readiness")
	}
	for range 2 {
		if err := platform.Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
		if !stores.Ready(ctx) {
			t.Fatal("upgrade not ready")
		}
	}
	if _, err := db.Exec(ctx, "INSERT INTO schema_migrations(name) VALUES ('unknown')"); err != nil {
		t.Fatal(err)
	}
	if platform.Migrate(ctx, db) == nil || stores.Ready(ctx) {
		t.Fatal("accepted unexpected history")
	}
}

func TestDB1Constraints(t *testing.T) {
	stores, _ := teststore.Open(t)
	ctx := t.Context()
	db := stores.DB
	if err := platform.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	customer, other, restaurant, rider, second := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	o1, o2, offer, work := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO actors(id,role) VALUES ($1,'customer'),($2,'customer'),($3,'restaurant'),($4,'rider'),($5,'rider')`, customer, other, restaurant, rider, second)
	exec("INSERT INTO restaurants(actor_id,lat,lng) VALUES ($1,0,0)", restaurant)
	err := platform.InTx(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO riders(actor_id) VALUES ($1),($2)", rider, second); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO rider_slots(rider_id,slot_no) VALUES ($1,1),($2,1)", rider, second)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	const order = `INSERT INTO orders(id,customer_id,restaurant_id,pickup_lat,pickup_lng,drop_lat,drop_lng,total,status) VALUES ($1,$2,$3,0,0,0,0,$4,$5)`
	const claim = `INSERT INTO create_keys(customer_id,key,fingerprint,order_id,response_json,response_status) VALUES ($1,$2,'x',$3,'{}',201)`
	const payment = `INSERT INTO payments(event_id,order_id,amount,signed_at,raw_digest) VALUES ($1,$2,$3,now(),'y')`
	const hold = `INSERT INTO offers(id,order_id,rider_id,slot_no,search_round,state,issued_at,expires_at,accepted_at)
 VALUES ($1,$2,$3,$4,$5,$6,now(),now()+interval '30s',now()+$7::integer*interval '1 second')`
	err = platform.InTx(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, claim, customer, "key", o1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, order, o1, customer, restaurant, 100, "READY")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(order, o2, customer, restaurant, 100, "PLACED")
	exec(payment, "event", o1, 100)
	exec(hold, offer, o1, rider, 1, 1, "PENDING", nil)
	exec("INSERT INTO outbox(id,order_id,generation,kind,due_at,next_publish_at,trace_id) VALUES ($1,$2,1,'MATCH',now(),now(),'test')", work, o1)
	reject := func(code, sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, sql, args...)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code || pg.ConstraintName == "" {
			t.Fatalf("expected constraint %s: %v", code, err)
		}
	}
	reject("23514", "INSERT INTO actors(role) VALUES ('root')")
	reject("23503", "INSERT INTO riders(actor_id) VALUES ($1)", customer)
	empty := uuid.New()
	exec("INSERT INTO actors(id,role) VALUES ($1,'rider')", empty)
	reject("23503", "INSERT INTO riders(actor_id) VALUES ($1)", empty)
	reject("23514", "INSERT INTO rider_slots(rider_id,slot_no) VALUES ($1,0)", rider)
	reject("23514", "INSERT INTO rider_slots(rider_id,slot_no) VALUES ($1,-1)", rider)
	reject("23505", "INSERT INTO rider_slots(rider_id,slot_no) VALUES ($1,1)", rider)
	reject("23514", "UPDATE restaurants SET lat='NaN'")
	reject("23503", order, uuid.New(), customer, uuid.New(), 100, "PLACED")
	reject("23503", order, uuid.New(), rider, restaurant, 100, "PLACED")
	reject("23514", order, uuid.New(), customer, restaurant, 0, "PLACED")
	for _, state := range []string{"INVALID", "CANCELLED", "DELIVERED"} {
		reject("23514", order, uuid.New(), customer, restaurant, 1, state)
	}
	reject("23505", claim, customer, "key", o2)
	reject("23505", claim, customer, "another", o1)
	reject("23503", claim, other, "key", o2)
	reject("23505", payment, "event", o2, 100)
	reject("23505", payment, "another", o1, 100)
	reject("23503", payment, "another", o2, 99)
	exec("UPDATE payments SET review_required=true")
	reject("23514", "UPDATE payments SET event_id='replaced'")
	reject("23505", hold, uuid.New(), o1, second, 1, 1, "PENDING", nil)
	reject("23505", hold, uuid.New(), o2, rider, 1, 1, "PENDING", nil)
	reject("23503", hold, uuid.New(), o2, rider, 2, 1, "PENDING", nil)
	reject("23514", hold, uuid.New(), o2, second, 1, 1, "UNKNOWN", nil)
	reject("23514", hold, uuid.New(), o2, second, 1, 1, "PENDING", 1)
	reject("23514", hold, uuid.New(), o2, second, 1, 1, "EXPIRED", nil)
	reject("23514", strings.Replace(hold, "30s", "31s", 1), uuid.New(), o2, second, 1, 1, "PENDING", nil)
	for _, offset := range []any{nil, -1, 30} {
		reject("23514", hold, uuid.New(), o2, second, 1, 1, "ASSIGNED", offset)
	}
	reject("23514", "UPDATE outbox SET consumed_at=now(),dead_at=now()")
	reject("23505", "INSERT INTO outbox(order_id,generation,kind,due_at,next_publish_at,trace_id) SELECT order_id,generation,kind,due_at,next_publish_at,trace_id FROM outbox")
	exec("UPDATE offers SET state='ASSIGNED',accepted_at=issued_at")
	exec("UPDATE offers SET state='CANCELLED',closed_at=now()")
	reject("23514", "UPDATE offers SET accepted_at=NULL")
	reject("23505", hold, uuid.New(), o1, second, 1, 2, "ASSIGNED", 1)
	reject("23505", hold, uuid.New(), o1, rider, 1, 1, "PENDING", nil)
	exec(hold, uuid.New(), o2, rider, 1, 1, "PENDING", nil)

	attempts := 0
	err = platform.InTx(ctx, db, func(tx pgx.Tx) error {
		attempts++
		if err := platform.LockRows(ctx, tx, platform.Locks{Orders: []uuid.UUID{o2, o1, o2}, Riders: []uuid.UUID{rider}, Offers: []uuid.UUID{offer}, Outbox: []uuid.UUID{work}}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE orders SET version=version+1"); err != nil {
			return err
		}
		if attempts == 1 {
			return &pgconn.PgError{Code: "40001"}
		}
		return nil
	})
	if err != nil || attempts != 2 {
		t.Fatalf("retry: %v", err)
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM orders WHERE version=2").Scan(&count); err != nil || count != 2 {
		t.Fatal("failed rollback")
	}
	exec(`INSERT INTO orders(customer_id,restaurant_id,pickup_lat,pickup_lng,drop_lat,drop_lng,total,status)
 SELECT $1,$2,0,0,0,0,100,'PLACED' FROM generate_series(1,2000)`, customer, restaurant)
	exec("ANALYZE orders")
	rows, err := db.Query(ctx, "EXPLAIN SELECT id FROM orders WHERE status='READY' ORDER BY status_since,id LIMIT 10")
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !strings.Contains(strings.Join(lines, " "), "orders_ready") {
		t.Fatalf("READY plan %v: %v", lines, err)
	}
}
