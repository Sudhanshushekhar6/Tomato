//go:build integration

package httpapi

import (
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRATE1(t *testing.T) {
	s := setupShop(t)
	id := s.place(t)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_STANDARD", "1,4")
	t.Setenv("RATE_SUPPORT", "1,1")
	log := slog.New(slog.DiscardHandler)
	replicas := make([]shop, 2)
	for i := range replicas {
		client := redis.NewClient(s.Presence.Redis.Options())
		t.Cleanup(func() { client.Close() })
		limits, err := LoadLimits(client, s.Presence.Namespace, log)
		if err != nil {
			t.Fatal(err)
		}
		replicas[i] = *s
		replicas[i].r = New(log, nil, s.Service, Services{Limits: limits, DB: s.DB, Tokens: s.Tokens})
	}
	path := createPath + "/" + id
	admitted := 0
	for _, w := range burst(16, func(i int) *httptest.ResponseRecorder { return replicas[i%2].call(path, s.customer, "", "") }) {
		if w.Code == 200 {
			admitted++
			continue
		}
		checkProblem(t, w, 429)
		if w.Header().Get("Retry-After") != "1" {
			t.Fatal("retry")
		}
	}
	if admitted != 4 {
		t.Fatalf("shared budget admitted %d", admitted)
	}
	if replicas[0].call(path, s.kitchen, "", "").Code != 200 {
		t.Fatal("principal isolation")
	}
	checkProblem(t, replicas[0].call(supportPath, s.customer, "{}", ""), 400)
	checkProblem(t, replicas[1].call(supportPath, s.customer, "{}", ""), 429)
	time.Sleep(1050 * time.Millisecond)
	if replicas[1].call(path, s.customer, "", "").Code != 200 {
		t.Fatal("refill")
	}
	bad := redis.NewClient(s.Presence.Redis.Options())
	bad.Close()
	l, err := LoadLimits(bad, s.Presence.Namespace, log)
	if err != nil {
		t.Fatal(err)
	}
	s.r = New(log, nil, s.Service, Services{Limits: l, DB: s.DB, Tokens: s.Tokens})
	checkProblem(t, s.call(supportPath, s.customer, "{}", ""), 503)
	checkProblem(t, s.call("/api/eval/actors", "", "{}", ""), 503)
	for i := range 5 {
		w := s.call(path, s.customer, "", "")
		if i == 4 {
			checkProblem(t, w, 429)
		} else if w.Code != 200 {
			t.Fatal("fallback")
		}
	}
}
