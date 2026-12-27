package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/gin-gonic/gin"
)

func request(r http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer canary")
	req.Header.Set("X-Request-ID", "canary")
	r.ServeHTTP(w, req)
	return w
}

func TestHealthAndErrors(t *testing.T) {
	var logs bytes.Buffer
	healthy := false
	r := New(slog.New(slog.NewJSONHandler(&logs, nil)), func(ctx context.Context) bool {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Second {
			t.Error("readiness missing deadline")
		}
		return healthy
	}, nil, Services{})
	r.GET("/panic", func(*gin.Context) { panic("canary") })
	seen := map[string]bool{}
	for _, tc := range []struct {
		method, path string
		status       int
		code         string
	}{
		{"GET", "/livez", 200, "ok"},
		{"GET", "/readyz", 503, "not_ready"},
		{"POST", "/livez", 405, "method_not_allowed"},
		{"GET", "/canary?key=canary", 404, "not_found"},
		{"GET", "/api/eval/actors", 404, "not_found"},
		{"POST", "/api/eval/actors", 404, "not_found"},
		{"GET", "/panic", 500, "internal_error"},
		{"GET", "/readyz", 200, "ready"},
	} {
		if tc.code == "ready" {
			healthy = true
		}
		logs.Reset()
		w := request(r, tc.method, tc.path)
		id := w.Header().Get("X-Request-ID")
		if id == "" || seen[id] || w.Code != tc.status || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s: unexpected response %d %s", tc.method, tc.path, w.Code, w.Body)
		}
		seen[id] = true
		var event map[string]any
		if json.Unmarshal(logs.Bytes(), &event) != nil || event["request_id"] != id || event["status"] != float64(tc.status) || strings.Contains(logs.String()+w.Body.String(), "canary") {
			t.Error("missing correlation or leaked data")
		}
		if tc.status == 200 {
			if w.Body.String() != `{"status":"`+tc.code+`"}` {
				t.Error(w.Body.String())
			}
			continue
		}
		var body map[string]map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		problem := body["error"]
		if len(body) != 1 || len(problem) != 3 || problem["code"] != tc.code || problem["request_id"] != id || problem["message"] == "" {
			t.Errorf("unexpected error envelope: %v", body)
		}
	}
}

func TestDocumentation(t *testing.T) {
	for _, fixtures := range []*eval.Service{nil, {}} {
		r := New(slog.Default(), func(context.Context) bool { return true }, fixtures, Services{WebhookSecret: []byte("server-only-canary")})
		checkDocumentation(t, r)
		for _, asset := range []string{"", "swagger-ui-bundle.js", "swagger-ui.css", "console.css", "console.js", "tracking.js", "assessment.js", "../router.go", "ui/assessment.js"} {
			w := request(r, "GET", "/docs?asset="+asset)
			want := 200
			if strings.Contains(asset, "/") || (asset == "assessment.js" && fixtures == nil) {
				want = 404
			}
			if w.Code != want || w.Body.Len() == 0 || bytes.Contains(w.Body.Bytes(), []byte("server-only-canary")) {
				t.Errorf("unexpected documentation asset %q: %d", asset, w.Code)
			}
			if asset == "" {
				if !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self'") ||
					!strings.Contains(w.Body.String(), "swagger-ui-bundle.js") ||
					strings.Contains(w.Body.String(), "id=\"movement\"") != (fixtures != nil) {
					t.Error("incorrect documentation isolation")
				}
			}
		}
	}
}

func checkDocumentation(t *testing.T, r *gin.Engine) {
	page := request(r, "GET", "/docs")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "/openapi.json") {
		t.Fatal("missing OpenAPI reference")
	}
	w := request(r, "GET", "/openapi.json")
	var doc struct {
		OpenAPI string
		Paths   map[string]map[string]struct {
			OperationID string
			Tags        []string
			Description string
			Responses   map[string]any
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &doc) != nil || doc.OpenAPI != "3.0.3" {
		t.Fatal("invalid spec")
	}
	seen := make(map[string]bool)
	for _, route := range r.Routes() {
		path := strings.NewReplacer(":id", "{id}", ":offerId", "{offerId}").Replace(route.Path)
		ops := doc.Paths[path]
		method := strings.ToLower(route.Method)
		op := ops[method]
		if op.OperationID == "" || seen[op.OperationID] || len(op.Tags) != 1 || op.Description == "" {
			t.Errorf("missing operation metadata or duplicate ID: %s", path)
		}
		seen[op.OperationID] = true
		code := "200"
		if path == "/api/orders" {
			code = "201"
		}
		if path == "/api/riders/{id}/location" {
			code = "204"
		}
		if ops[method].Responses[code] == nil {
			t.Errorf("undocumented %s %s", method, route.Path)
		}
		if strings.HasPrefix(path, "/api/") && ops[method].Responses["429"] == nil {
			t.Errorf("missing rate limit response for %s %s", method, route.Path)
		}
		delete(ops, method)
		if len(ops) == 0 {
			delete(doc.Paths, path)
		}
	}
	if len(doc.Paths) > 0 {
		t.Fatal("spec includes unimplemented routes")
	}
}
