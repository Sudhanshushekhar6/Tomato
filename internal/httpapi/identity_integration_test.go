//go:build integration

package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/Sudhanshushekhar6/Tomato/internal/support"
	"github.com/Sudhanshushekhar6/Tomato/internal/teststore"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func fixtures(t *testing.T) (*eval.Service, *gin.Engine, *bytes.Buffer) {
	t.Helper()
	stores, ns := teststore.Open(t)
	if err := platform.Migrate(t.Context(), stores.DB); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewTokens(rand.Text()+rand.Text(), "tomato", "tomato-api")
	if err != nil {
		t.Fatal(err)
	}
	svc := &eval.Service{DB: stores.DB, Tokens: tokens, Presence: riders.Presence{Redis: stores.Redis, Namespace: ns, DB: stores.DB, RadiusKM: 5, Metrics: &riders.Metrics{}}, MaxActors: 1000, MaxSlots: 5000}
	logs := new(bytes.Buffer)
	log := slog.New(slog.NewJSONHandler(logs, nil))
	reader := tracking.Reader{DB: svc.DB, Locations: svc.Presence, SpeedKMH: 20}
	return svc, New(log, stores.Ready, svc, Services{
		Support:  &support.Service{Reader: reader, Log: log},
		Tracking: tracking.New(reader, log),
		Dispatch: dispatch.New(svc.Presence, ns+":match", log), Presence: svc.Presence, DB: svc.DB, Tokens: tokens, WebhookSecret: []byte(os.Getenv("PAYMENT_WEBHOOK_SECRET"))}), logs
}

func TestAPI1LOC1Seeds(t *testing.T) {
	s, r, logs := fixtures(t)
	ctx := t.Context()
	client := s.Presence.Redis
	ns := s.Presence.Namespace
	before, err := client.Time(ctx).Result()
	if err != nil {
		t.Fatal("Redis TIME")
	}
	w := post(r, `{"riders":3,"restaurants":2,"customers":1,"near":{"lat":12.97,"lng":77.59},"rider_capacity":2}`, "application/json")
	var groups map[string][]map[string]any
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &groups) != nil || len(groups) != 3 {
		t.Fatalf("actor response %d", w.Code)
	}
	ids, tokens := map[string]bool{}, map[string]bool{}
	for _, tc := range []struct {
		key           string
		role          auth.Role
		count, fields int
	}{
		{"riders", auth.Rider, 3, 3}, {"restaurants", auth.Restaurant, 2, 2}, {"customers", auth.Customer, 1, 2},
	} {
		if len(groups[tc.key]) != tc.count {
			t.Fatal("wrong count")
		}
		for _, a := range groups[tc.key] {
			id, _ := a["id"].(string)
			token, _ := a["token"].(string)
			p, err := s.Tokens.Authenticate(ctx, s.DB, token)
			if err != nil || p.ID.String() != id || p.Role != tc.role || len(a) != tc.fields || ids[id] || tokens[token] || strings.Contains(logs.String(), token) {
				t.Fatal("invalid actor shape, claims, uniqueness or logs")
			}
			ids[id], tokens[token] = true, true
			switch tc.role {
			case auth.Rider:
				var slots int
				if err := s.DB.QueryRow(ctx, "SELECT count(*) FROM rider_slots WHERE rider_id=$1", id).Scan(&slots); err != nil || slots != 2 || a["capacity"] != float64(2) {
					t.Fatal("capacity mismatch")
				}
				pos, err := client.GeoPos(ctx, ns+":geo", id).Result()
				if err != nil || len(pos) != 1 || pos[0] == nil || math.Abs(pos[0].Longitude-77.59) > .0011 || math.Abs(pos[0].Latitude-12.97) > .0011 {
					t.Fatal("GEO seed")
				}
				seen, err := client.ZScore(ctx, ns+":seen", id).Result()
				after, timeErr := client.Time(ctx).Result()
				if err != nil || timeErr != nil || int64(seen) < before.UnixMilli() || int64(seen) > after.UnixMilli() {
					t.Fatal("heartbeat not set from Redis TIME")
				}
			case auth.Restaurant:
				var found bool
				if err := s.DB.QueryRow(ctx, "SELECT lat=12.97 AND lng=77.59 FROM restaurants WHERE actor_id=$1", id).Scan(&found); err != nil || !found {
					t.Fatal("pickup mismatch")
				}
			}
		}
	}
	for _, suffix := range []string{":seen", ":geo"} {
		if client.ZCard(ctx, ns+suffix).Val() != 3 {
			t.Fatal("unexpected rider count")
		}
	}
}

func TestAPI1Failure(t *testing.T) {
	s, r, _ := fixtures(t)
	ctx := t.Context()
	// Force a script error, then verify disabled actors and scoped cleanup.
	if err := s.Presence.Redis.Set(ctx, s.Presence.Namespace+":seen", "wrongtype", 0).Err(); err != nil {
		t.Fatal("Redis setup")
	}
	w := post(r, example, "application/json")
	checkProblem(t, w, 503)
	if strings.Contains(w.Body.String(), "token") {
		t.Fatal("credentials in error")
	}
	var total, enabled int
	if err := s.DB.QueryRow(ctx, "SELECT count(*),count(*) FILTER(WHERE enabled) FROM actors").Scan(&total, &enabled); err != nil || total != 3 || enabled != 0 {
		t.Fatal("failed fixtures must stay disabled")
	}
	if count, err := s.Presence.Redis.ZCard(ctx, s.Presence.Namespace+":geo").Result(); err != nil || count != 0 {
		t.Fatal("partial GEO seed")
	}
	if _, err := s.DB.Exec(ctx, "ALTER TABLE rider_slots ADD CONSTRAINT fail_seed CHECK(slot_no<3)"); err != nil {
		t.Fatal(err)
	}
	checkProblem(t, post(r, strings.Replace(example, ":2}", ":3}", 1), "application/json"), 503)
	if err := s.DB.QueryRow(ctx, "SELECT count(*) FROM actors").Scan(&total); err != nil || total != 3 {
		t.Fatal("SQL provisioning did not roll back")
	}
}

func TestAUTH1Scopes(t *testing.T) {
	s, r, logs := fixtures(t)
	ctx := t.Context()
	a, err := s.Create(ctx, eval.Request{Customers: 2, Riders: 2, Restaurants: 2, Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	adminToken := func(id uuid.UUID) (string, error) {
		var token string
		err := platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
			var err error
			token, err = s.Tokens.AdminToken(ctx, tx, id)
			return err
		})
		return token, err
	}
	token, err := adminToken(uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := s.Tokens.Authenticate(ctx, s.DB, token)
	if err != nil || admin.Role != auth.Admin {
		t.Fatal("admin issuance")
	}
	if _, err := adminToken(admin.ID); err != nil {
		t.Fatal("admin reissue")
	}
	if _, err := adminToken(a.Customers[0].ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("upgraded customer")
	}
	order, offer := uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO orders(id,customer_id,restaurant_id,pickup_lat,pickup_lng,drop_lat,drop_lng,total,status) VALUES ($1,$2,$3,0,0,0,0,100,'READY')`, order, a.Customers[0].ID, a.Restaurants[0].ID)
	exec(`INSERT INTO offers(id,order_id,rider_id,slot_no,state,search_round,issued_at,expires_at) VALUES ($1,$2,$3,1,'PENDING',1,now(),now()+interval '30s')`, offer, order, a.Riders[0].ID)
	// Protected test-only handlers exercise middleware and service policies
	// without publishing later-phase business endpoints.
	r.GET("/r/:id/:offer", Authorize(s.Tokens, s.DB, auth.Rider), func(c *gin.Context) {
		id, ok := PathID(c, "id")
		if !ok {
			return
		}
		offerID, ok := PathID(c, "offer")
		if !ok {
			return
		}
		if err := Principal(c).CheckOffer(ctx, s.DB, id, offerID); err != nil {
			problem(c, err)
			return
		}
		c.Status(204)
	})
	read := func(c *gin.Context) {
		if err := Principal(c).CheckOrder(ctx, s.DB, order); err != nil {
			problem(c, err)
			return
		}
		c.Status(204)
	}
	r.GET("/order", Authorize(s.Tokens, s.DB, auth.Customer, auth.Restaurant, auth.Rider, auth.Admin), read)
	r.GET("/own", Authorize(s.Tokens, s.DB, auth.Customer), read)
	check := func(path string, status int, headers ...string) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		for _, h := range headers {
			req.Header.Add("Authorization", h)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if status != 204 {
			checkProblem(t, w, status)
		} else if w.Code != status {
			t.Fatalf("got %d", w.Code)
		}
	}
	rider := "Bearer " + a.Riders[0].Token
	customer := "Bearer " + a.Customers[0].Token
	restaurant := "Bearer " + a.Restaurants[0].Token
	other := "Bearer " + a.Riders[1].Token
	path := "/r/" + a.Riders[0].ID.String() + "/" + offer.String()
	check(path, 401)
	check(path, 401, "Bearer forged")
	check(path, 401, "Basic "+a.Riders[0].Token)
	check(path, 401, rider, rider)
	check(path, 204, rider)
	check(path, 404, other)
	check("/r/"+a.Riders[1].ID.String()+"/"+offer.String(), 404, other)
	check("/r/bad/"+offer.String(), 400, rider)
	for _, h := range []string{restaurant, customer, "Bearer " + token} {
		check(path, 403, h)
		check("/order", 204, h)
	}
	check("/own", 204, customer)
	for _, h := range []string{restaurant, rider, "Bearer " + token} {
		check("/own", 403, h)
	}
	check("/own", 404, "Bearer "+a.Customers[1].Token)
	check("/order", 404, "Bearer "+a.Customers[1].Token)
	check("/order", 404, "Bearer "+a.Restaurants[1].Token)
	check("/order", 404, rider)
	exec("UPDATE offers SET state='ASSIGNED',accepted_at=issued_at")
	check("/order", 204, rider)
	check("/order", 404, other)
	exec("UPDATE offers SET state='COMPLETED',closed_at=now()")
	check("/order", 404, rider)
	forged, err := s.Tokens.Issue(auth.Principal{ID: a.Customers[0].ID, Role: auth.Admin, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	check("/order", 401, "Bearer "+forged)
	missing, err := s.Tokens.Issue(auth.Principal{ID: uuid.New(), Role: auth.Admin, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	check("/order", 401, "Bearer "+missing)
	check("/r/"+a.Riders[0].ID.String()+"/"+uuid.NewString(), 404, rider)
	exec("UPDATE actors SET enabled=false WHERE id=$1", admin.ID)
	if _, err := adminToken(admin.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("disabled admin")
	}
	check("/order", 401, "Bearer "+token)
	exec("UPDATE actors SET token_version=token_version+1 WHERE id=$1", a.Riders[0].ID)
	check(path, 401, rider)
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), a.Riders[0].Token) {
		t.Fatal("credential in log")
	}
}
