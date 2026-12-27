package support

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAI1Protocol(t *testing.T) {
	key := rand.Text()
	for _, tc := range []struct {
		name string
		code int
		body string
		ok   bool
	}{
		{"two calls", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"content":"DELIVERED","tool_calls":[{"id":"a","type":"function","function":{"name":"get_order_snapshot","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"get_delay_evidence","arguments":"{}"}}]}}]}`, true},
		{"rate limit", 429, "", false}, {"outage", 503, "", false}, {"malformed", 200, "{", false},
		{"oversize", 200, strings.Repeat(" ", 65537), false},
		{"invented", 200, `{"choices":[{"finish_reason":"stop","message":{"content":"DELIVERED"}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string
					Tools    []json.RawMessage
					Messages []map[string]string
				}
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+key || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Tools) != 3 || len(req.Messages) != 2 || req.Messages[1]["content"] != "Why is it late?" || req.Model != "scripted" {
					t.Error("protocol")
				}
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			t.Setenv("LLM_TIMEOUT", "1s")
			t.Setenv("LLM_PROVIDER", "chat-completions")
			t.Setenv("LLM_API_KEY", key)
			t.Setenv("LLM_MODEL", "scripted")
			t.Setenv("LLM_ENDPOINT", server.URL)
			provider, timeout, err := LoadModel()
			if err != nil || timeout != time.Second {
				t.Fatal("load model")
			}
			m := provider.(*chatModel)
			m.client.Transport = server.Client().Transport
			calls, err := m.PlanTools(t.Context(), "Why is it late?", tools())
			choice, valid := validate(calls)
			if (err == nil) != tc.ok || valid != tc.ok || valid && choice != delay {
				t.Fatal("unexpected protocol result")
			}
		})
	}
}

func TestAI2Configuration(t *testing.T) {
	t.Setenv("LLM_TIMEOUT", "")
	t.Setenv("LLM_PROVIDER", "disabled")
	if m, _, err := LoadModel(); err != nil || m != nil {
		t.Fatal("default provider")
	}
	t.Setenv("LLM_PROVIDER", "chat-completions")
	for _, url := range []string{"http://example.org", "https://user:canary@example.org", "https://example.org/?key=canary"} {
		t.Setenv("LLM_ENDPOINT", url)
		if _, _, err := LoadModel(); err == nil || strings.Contains(err.Error(), "canary") {
			t.Fatal("unsafe endpoint")
		}
	}
	t.Setenv("LLM_ENDPOINT", "https://example.org/v1/chat/completions")
	t.Setenv("LLM_API_KEY", "")
	if m, _, err := LoadModel(); err != nil || m != nil {
		t.Fatal("missing credentials")
	}
	for _, d := range []string{"0", "-1s", "4s", "bad"} {
		t.Setenv("LLM_TIMEOUT", d)
		if _, _, err := LoadModel(); err == nil {
			t.Fatal("timeout")
		}
	}
}

func TestAI2Arguments(t *testing.T) {
	good := Call{snapshotTool, "{}"}
	for _, bad := range [][]Call{nil, {{delayTool, "{}"}}, {{"delete", "{}"}}, {good, good}, {good, good, good}, {{snapshotTool, "null"}}, {{snapshotTool, "[]"}}, {{snapshotTool, "{}{}"}}, {{snapshotTool, `{"sql":"select"}`}}, {{snapshotTool, `{"order_id":"foreign"}`}}} {
		if _, ok := validate(bad); ok {
			t.Fatal("unsafe plan")
		}
	}
}

func TestAI2HTTPTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(100 * time.Millisecond) }))
	defer server.Close()
	m := chatModel{client: server.Client(), endpoint: server.URL}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.PlanTools(ctx, "where", tools()); err == nil {
		t.Fatal("accepted timeout")
	}
}

func TestAI1DelayBoundaries(t *testing.T) {
	for _, tc := range []struct {
		status string
		age    time.Duration
		reason string
	}{
		{"PLACED", 5 * time.Minute, "RESTAURANT_WAIT"},
		{"ACCEPTED", 15 * time.Minute, "PREPARATION"},
		{"PICKED_UP", 30 * time.Minute, "IN_TRANSIT_DELAY"},
	} {
		s := tracking.Snapshot{Event: tracking.Event{Status: tc.status}}
		if classify(s, evidence{paid: true, stageAge: tc.age}) != "UNKNOWN" || classify(s, evidence{paid: true, stageAge: tc.age + time.Second}) != tc.reason {
			t.Error(tc.reason)
		}
	}
	s := tracking.Snapshot{Event: tracking.Event{Status: "READY"}}
	if classify(s, evidence{expired: true, exhausted: true}) != "NO_RIDER" {
		t.Error("dispatch precedence")
	}
	s.Assigned = true
	s.Status = "PICKED_UP"
	s.Reason = "RIDER_OFFLINE"
	if classify(s, evidence{stageAge: time.Hour}) != "RIDER_OFFLINE" {
		t.Error("offline precedence")
	}
}
