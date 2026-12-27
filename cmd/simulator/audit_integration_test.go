//go:build integration

package main

import (
	"testing"

	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/teststore"
	"github.com/google/uuid"
)

func TestSIM1Audit(t *testing.T) {
	stores, _ := teststore.Open(t)
	ctx := t.Context()
	if err := platform.Migrate(ctx, stores.DB); err != nil {
		t.Fatal(err)
	}
	c, r := uuid.New(), uuid.New()
	run := func(q string, args ...any) {
		if _, err := stores.DB.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("INSERT INTO actors(id,role) VALUES($1,'customer'),($2,'restaurant')", c, r)
	run("INSERT INTO restaurants(actor_id,lat,lng) VALUES($1,0,0)", r)
	check := func() map[string]int {
		var faults map[string]int
		if err := stores.DB.QueryRow(ctx, checks, []uuid.UUID{c}).Scan(&faults, nil, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		return faults
	}
	if len(check()) != 0 {
		t.Fatal("empty schema")
	}
	run("INSERT INTO orders(customer_id,restaurant_id,pickup_lat,pickup_lng,drop_lat,drop_lng,total,status) VALUES($1,$2,0,0,0,0,100,'READY')", c, r)
	f := check()
	if f["stranded"] != 1 || f["payment"] != 1 || f["history head"] != 1 {
		t.Fatal("missed corruption")
	}
}
