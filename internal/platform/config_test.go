package platform

import (
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	t.Setenv("DISPATCH_RADIUS_KM", "")
	t.Setenv("ETA_SPEED_KMH", "")
	t.Setenv("EVAL_ENABLED", "")
	t.Setenv("PAYMENT_WEBHOOK_SECRET", t.Name())
	t.Setenv("DATABASE_URL", "postgres://localhost/tomato")
	t.Setenv("REDIS_URL", "redis://localhost/0")
	t.Setenv("PORT", "")
	cfg, err := LoadConfig(false)
	if err != nil || cfg.SpeedKMH != 20 || cfg.SearchRadiusKM != 5 || cfg.Address != ":8080" || cfg.Postgres.MaxConns != 16 || cfg.Redis.MaxActiveConns != 16 {
		t.Fatalf("invalid default configuration: %v", err)
	}
	t.Setenv("PORT", "9090")
	t.Setenv("ETA_SPEED_KMH", "25")
	t.Setenv("DISPATCH_RADIUS_KM", "1.25")
	if cfg, err := LoadConfig(false); err != nil || cfg.SpeedKMH != 25 || cfg.SearchRadiusKM != 1.25 || cfg.Address != ":9090" {
		t.Errorf("port override failed: %v", err)
	}
	t.Setenv("PAYMENT_WEBHOOK_SECRET", "")
	if _, err := LoadConfig(false); err == nil {
		t.Fatal("missing payment secret")
	}
	t.Setenv("REDIS_URL", "")
	if _, err := LoadConfig(true); err != nil {
		t.Errorf("migrate should require only PostgreSQL: %v", err)
	}
}

func TestFixtureSettings(t *testing.T) {
	t.Setenv("PAYMENT_WEBHOOK_SECRET", t.Name())
	t.Setenv("DATABASE_URL", "postgres://localhost/tomato")
	t.Setenv("REDIS_URL", "redis://localhost/0")
	t.Setenv("PORT", "")
	t.Setenv("EVAL_MAX_ACTORS", "")
	t.Setenv("EVAL_MAX_SLOTS", "")
	for _, flag := range []string{"", "false", "true", "1", "TRUE", "canary"} {
		t.Setenv("EVAL_ENABLED", flag)
		cfg, err := LoadConfig(false)
		valid := flag == "" || flag == "false" || flag == "true"
		if valid != (err == nil) || cfg.EvalEnabled != (flag == "true") {
			t.Fatal("unexpected evaluation gate")
		}
		if cfg.EvalEnabled && (cfg.MaxActors != 1000 || cfg.MaxSlots != 5000) {
			t.Fatal("invalid defaults")
		}
	}
	t.Setenv("EVAL_ENABLED", "true")
	t.Setenv("EVAL_MAX_ACTORS", "42")
	t.Setenv("EVAL_MAX_SLOTS", "12")
	if cfg, err := LoadConfig(false); err != nil || cfg.MaxActors != 42 || cfg.MaxSlots != 12 {
		t.Fatal("invalid limits")
	}
	for _, key := range []string{"EVAL_MAX_ACTORS", "EVAL_MAX_SLOTS"} {
		t.Run(key, func(t *testing.T) {
			for _, raw := range []string{"0", "-1", "canary", "2147483648"} {
				t.Setenv(key, raw)
				if _, err := LoadConfig(false); err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "canary") {
					t.Fatal("unsafe budget error")
				}
			}
		})
	}
	t.Setenv("JWT_SECRET", "canary")
	if _, err := LoadTokens(); err == nil || strings.Contains(err.Error(), "canary") {
		t.Fatal("unsafe JWT config")
	}
}

func TestInvalidConfig(t *testing.T) {
	t.Setenv("PAYMENT_WEBHOOK_SECRET", t.Name())
	t.Setenv("DATABASE_URL", "postgres://localhost/tomato")
	t.Setenv("REDIS_URL", "redis://localhost")
	t.Setenv("PORT", "8080")
	for _, tc := range []struct{ key, value string }{
		{"ETA_SPEED_KMH", "NaN"}, {"ETA_SPEED_KMH", "0"}, {"ETA_SPEED_KMH", "201"}, {"DISPATCH_RADIUS_KM", "NaN"}, {"DISPATCH_RADIUS_KM", "+Inf"}, {"DISPATCH_RADIUS_KM", "0"}, {"DISPATCH_RADIUS_KM", "-2"},
		{"DATABASE_URL", ""}, {"DATABASE_URL", "postgres://canary@localhost"},
		{"DATABASE_URL", "postgres://canary@localhost/db?sslmode=invalid"},
		{"REDIS_URL", ""}, {"REDIS_URL", "redis://canary@localhost/invalid"},
		{"REDIS_URL", "http://canary"}, {"PORT", "0"}, {"PORT", "65536"}, {"PORT", "canary"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := LoadConfig(false)
			if err == nil || !strings.Contains(err.Error(), tc.key) || strings.Contains(err.Error(), "canary") {
				t.Error("expected a safe configuration error naming the variable")
			}
		})
	}
}

func TestRoutingSettings(t *testing.T) {
	t.Setenv("PAYMENT_WEBHOOK_SECRET", t.Name())
	t.Setenv("DATABASE_URL", "postgres://localhost/tomato")
	t.Setenv("REDIS_URL", "redis://localhost/0")
	for _, b := range []string{"", "true", "false", "oops"} {
		for _, z := range []string{"", "true", "false", "oops"} {
			t.Setenv("BATCHING_ENABLED", b)
			t.Setenv("SURGE_ENABLED", z)
			c, err := LoadConfig(false)
			if (err != nil) != (b == "oops" || z == "oops") || err == nil && (c.Batching != (b == "true") || c.Surge != (z == "true")) {
				t.Fatal("invalid routing configuration")
			}
		}
	}
}
