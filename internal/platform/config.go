package platform

import (
	"errors"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type Config struct {
	SearchRadiusKM, SpeedKMH     float64
	Address                      string
	WebhookSecret                []byte
	Postgres                     *pgxpool.Config
	Redis                        *redis.Options
	EvalEnabled, Batching, Surge bool
	MaxActors, MaxSlots          int
}

func LoadTokens() (*auth.Tokens, error) {
	return auth.NewTokens(os.Getenv("JWT_SECRET"), os.Getenv("JWT_ISSUER"), os.Getenv("JWT_AUDIENCE"))
}

func budget(name string, fallback int) (int, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseUint(raw, 10, 31)
	if err != nil || n == 0 {
		return 0, errors.New(name + " must be a positive 32-bit integer")
	}
	return int(n), nil
}

// LoadConfig validates only the dependencies used by the selected command.
// Parser errors may contain credentials and must not reach startup logs.
func LoadConfig(databaseOnly bool) (Config, error) {
	raw := os.Getenv("DATABASE_URL")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || len(u.Path) < 2 {
		return Config{}, errors.New("DATABASE_URL must specify a PostgreSQL host and database")
	}
	pg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return Config{}, errors.New("invalid DATABASE_URL")
	}
	pg.MaxConns = 16
	pg.MinConns = 0
	pg.MaxConnIdleTime = 5 * time.Minute
	pg.MaxConnLifetime = 30 * time.Minute
	pg.ConnConfig.ConnectTimeout = 3 * time.Second
	cfg := Config{Postgres: pg}
	if databaseOnly {
		return cfg, nil
	}

	raw = os.Getenv("REDIS_URL")
	u, err = url.Parse(raw)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" {
		return Config{}, errors.New("REDIS_URL must specify a Redis host")
	}
	r, err := redis.ParseURL(raw)
	if err != nil || r.DB < 0 {
		return Config{}, errors.New("invalid REDIS_URL")
	}
	r.PoolSize = 16
	r.MaxActiveConns = 16
	r.DialTimeout = time.Second
	r.DialerRetries = 1
	r.ReadTimeout = time.Second
	r.WriteTimeout = time.Second
	r.PoolTimeout = time.Second
	r.ContextTimeoutEnabled = true
	r.MaxRetries = -1
	cfg.Redis = r
	for name, flag := range map[string]*bool{"BATCHING_ENABLED": &cfg.Batching, "SURGE_ENABLED": &cfg.Surge} {
		switch os.Getenv(name) {
		case "true":
			*flag = true
		case "", "false":
		default:
			return Config{}, errors.New(name + " must be true or false")
		}
	}
	cfg.SpeedKMH = 20
	if raw := os.Getenv("ETA_SPEED_KMH"); raw != "" {
		speed, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(speed >= 1 && speed <= 200) {
			return Config{}, errors.New("ETA_SPEED_KMH must be between 1 and 200")
		}
		cfg.SpeedKMH = speed
	}
	cfg.SearchRadiusKM = 5
	if raw := os.Getenv("DISPATCH_RADIUS_KM"); raw != "" {
		radius, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(radius > 0) || math.IsInf(radius, 0) {
			return Config{}, errors.New("DISPATCH_RADIUS_KM must be a positive finite number")
		}
		cfg.SearchRadiusKM = radius
	}
	secret := os.Getenv("PAYMENT_WEBHOOK_SECRET")
	if strings.TrimSpace(secret) == "" || secret == os.Getenv("JWT_SECRET") {
		return Config{}, errors.New("PAYMENT_WEBHOOK_SECRET must be set independently")
	}
	cfg.WebhookSecret = []byte(secret)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return Config{}, errors.New("PORT must be between 1 and 65535")
	}
	cfg.Address = ":" + strconv.Itoa(int(n))
	switch os.Getenv("EVAL_ENABLED") {
	case "", "false":
	case "true":
		cfg.EvalEnabled = true
		if cfg.MaxActors, err = budget("EVAL_MAX_ACTORS", 1000); err != nil {
			return Config{}, err
		}
		if cfg.MaxSlots, err = budget("EVAL_MAX_SLOTS", 5000); err != nil {
			return Config{}, err
		}
	default:
		return Config{}, errors.New("EVAL_ENABLED must be true or false")
	}
	return cfg, nil
}
