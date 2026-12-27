package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSIM1Safety(t *testing.T) {
	c := config{Base: "http://localhost:8080", Customers: 1, Riders: 1, Restaurants: 1, Orders: 2, Capacity: 1, Timeout: time.Second, Drain: time.Second, Duration: time.Second, Sample: 1, Ping: time.Second, Poll: time.Second}
	if !c.valid() {
		t.Fatal("valid profile rejected")
	}
	for _, u := range []string{"http://example.org", "https://user:pass@example.org", "https://example.org/?secret=1"} {
		c.Base = u
		if c.valid() {
			t.Fatal("unsafe base URL")
		}
	}
	b, err := json.Marshal(report{Config: c})
	if err != nil || strings.Contains(string(b), "secret") {
		t.Fatal("report includes URL")
	}
	p := quantiles([]float64{1, 4, 3, 2})
	if p.P50 != 2 || p.P95 != 4 || p.P99 != 4 {
		t.Fatal(p)
	}
}

func TestSIM1ProvisionFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/eval/actors" {
			t.Error("fixture route")
		}
		w.WriteHeader(503)
	}))
	defer server.Close()
	r, ok := run(context.Background(), config{Base: server.URL, Timeout: time.Second})
	if ok || r.Failures != 1 || r.Errors["provision"] != 1 {
		t.Fatal("missing failure")
	}
}
