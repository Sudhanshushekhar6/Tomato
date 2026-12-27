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

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
)

const actorPath = "/api/eval/actors"
const example = `{"riders":1,"restaurants":1,"customers":1,"near":{"lat":12.97,"lng":77.59},"rider_capacity":2}`

func post(r http.Handler, body, contentType string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", actorPath, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	r.ServeHTTP(w, req)
	return w
}

func checkProblem(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	var envelope map[string]map[string]string
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &envelope) != nil || len(envelope) != 1 {
		t.Fatalf("expected error %d, got %d", status, w.Code)
	}
	e := envelope["error"]
	if len(e) != 3 || e["request_id"] == "" || e["request_id"] != w.Header().Get("X-Request-ID") || e["code"] == "" || e["message"] == "" {
		t.Fatal("incorrect error envelope")
	}
}

func TestAPI1Validation(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	r := New(log, func(context.Context) bool { return true }, &eval.Service{MaxActors: 4, MaxSlots: 4}, Services{})
	for _, body := range []string{"", "{}", "null", "[]", example + "{}", example[:len(example)-1], `{"admin":"canary",` + example[1:],
		`{"riders":1,` + example[1:], `{"rid\u0065rs":1,` + example[1:],
		strings.Replace(example, "riders", "Riders", 1), strings.Replace(example, `"lat":`, `"lat":0,"lat":`, 1),
		strings.Replace(example, `"lng":77.59`, `"lng":null`, 1), strings.Replace(example, `"customers":1,`, "", 1),
		strings.Replace(example, "12.97", "85.052", 1), strings.Replace(example, "77.59", "-181", 1),
		strings.Replace(example, "77.59", "1e999", 1), strings.Replace(example, ":2}", ":0}", 1),
		strings.Replace(example, ":2}", ":5}", 1), strings.Replace(example, ":1,", ":3,", 1),
		strings.Replace(example, ":1,", ":-1,", 1), strings.Replace(example, ":1,", ":null,", 1),
		strings.Replace(example, ":1,", ":1.1,", 1), strings.Replace(example, ":1,", ":9223372036854775807,", 1)} {
		checkProblem(t, post(r, body, "application/json"), 400)
	}
	checkProblem(t, post(r, strings.Repeat(" ", 65537), "application/json"), 413)
	checkProblem(t, post(r, example, "text/plain"), 415)
	checkProblem(t, post(r, example, ""), 415)
	zero := strings.ReplaceAll(example, ":1,", ":0,")
	w := post(r, zero, "application/json; charset=UTF-8")
	if w.Code != 200 || w.Body.String() != `{"riders":[],"restaurants":[],"customers":[]}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("zero-array contract")
	}
	if strings.Contains(logs.String(), "canary") || strings.Contains(logs.String(), "12.97") {
		t.Fatal("logged body")
	}
}
