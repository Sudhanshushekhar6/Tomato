package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// Redis TIME keeps all replicas on the same refill clock. Return milliseconds
// until the next token, or zero when the request has consumed a token.
var takeToken = redis.NewScript(`
local t=redis.call('TIME')
local now=t[1]*1000+math.floor(t[2]/1000)
local rate,burst=tonumber(ARGV[1]),tonumber(ARGV[2])
local old=redis.call('HMGET',KEYS[1],'stamp','tokens')
local tokens=math.min(burst,(tonumber(old[2]) or burst)+math.max(0,now-(tonumber(old[1]) or now))*rate/1000)
local wait=0
if tokens>=1 then tokens=tokens-1 else wait=math.ceil((1-tokens)*1000/rate) end
redis.call('HSET',KEYS[1],'stamp',now,'tokens',tokens)
redis.call('PEXPIRE',KEYS[1],math.ceil(burst*1000/rate)+1000)
return wait`)

type budget struct {
	rate  float64
	burst int
}
type bucket struct {
	at     time.Time
	tokens float64
}
type Limits struct {
	client             *redis.Client
	prefix             string
	budgets            map[string]budget
	mu                 sync.Mutex
	local              map[string]bucket
	rejected, degraded atomic.Int64
	log                *slog.Logger
}

func LoadLimits(client *redis.Client, namespace string, log *slog.Logger) (*Limits, error) {
	if os.Getenv("RATE_LIMIT_ENABLED") == "false" {
		return nil, nil
	}
	if v := os.Getenv("RATE_LIMIT_ENABLED"); v != "" && v != "true" {
		return nil, errors.New("invalid RATE_LIMIT_ENABLED")
	}
	l := &Limits{client: client, prefix: namespace + ":rate:", log: log, local: make(map[string]bucket), budgets: map[string]budget{}}
	for name, defaultValue := range map[string]string{"STANDARD": "10,30", "KITCHEN": "50,600", "SUPPORT": "10,5", "EVAL": "10,5", "WEBHOOK": "100,500", "ANONYMOUS": "10,30"} {
		raw := os.Getenv("RATE_" + name)
		if raw == "" {
			raw = defaultValue
		}
		a, b, _ := strings.Cut(raw, ",")
		rate, e1 := strconv.Atoi(a)
		burst, e2 := strconv.Atoi(b)
		if e1 != nil || e2 != nil || rate < 1 || burst < 1 || rate > 100000 || burst > 100000 {
			return nil, errors.New("invalid RATE_" + name)
		}
		v := budget{float64(rate), burst}
		if name == "SUPPORT" || name == "EVAL" {
			v.rate /= 60
		}
		l.budgets[name] = v
	}
	return l, nil
}

func (l *Limits) fallback(key string, b budget) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	v, ok := l.local[key]
	if !ok {
		if len(l.local) >= 8192 {
			for id, item := range l.local {
				if now.Sub(item.at) > time.Minute {
					delete(l.local, id)
				}
			}
			if len(l.local) >= 8192 {
				return 1000
			}
		}
		v.tokens = float64(b.burst)
	} else {
		v.tokens = math.Min(float64(b.burst), v.tokens+now.Sub(v.at).Seconds()*b.rate)
	}
	v.at = now
	var wait int64
	if v.tokens >= 1 {
		v.tokens--
	} else {
		wait = int64(math.Ceil((1 - v.tokens) * 1000 / b.rate))
	}
	l.local[key] = v
	return wait
}

func (l *Limits) check(c *gin.Context, class, subject string) bool {
	b := l.budgets[class]
	key := l.prefix + class + ":" + c.Request.Method + ":" + c.FullPath() + ":" + subject
	ctx, cancel := context.WithTimeout(c.Request.Context(), 500*time.Millisecond)
	defer cancel()
	wait, err := takeToken.Run(ctx, l.client, []string{key}, b.rate, b.burst).Int64()
	if err != nil {
		count := l.degraded.Add(1)
		if count%100 == 1 {
			l.log.Warn("rate store unavailable", "class", class, "errors", count)
		}
		if class == "SUPPORT" || class == "EVAL" {
			problem(c, err)
			return false
		}
		wait = l.fallback(key, b)
	}
	if wait == 0 {
		return true
	}
	count := l.rejected.Add(1)
	if count%100 == 1 {
		l.log.Info("rate limited", "class", class, "rejected", count)
	}
	c.Header("Retry-After", strconv.FormatInt(max(1, (wait+999)/1000), 10))
	fail(c, 429, "rate_limited", "Request budget exhausted")
	return false
}

func (l *Limits) middleware(c *gin.Context) {
	switch c.FullPath() {
	case "/api/eval/actors":
		l.check(c, "EVAL", c.ClientIP())
	case "/api/payments/webhook":
		l.check(c, "WEBHOOK", c.ClientIP())
	default:
		c.Set("limits", l)
	}
}

func allowedRequest(c *gin.Context, p auth.Principal) bool {
	v, ok := c.Get("limits")
	if !ok {
		return true
	}
	l := v.(*Limits)
	if p.Role == "" {
		return l.check(c, "ANONYMOUS", c.ClientIP())
	}
	class := "STANDARD"
	if c.FullPath() == "/api/support/ask" {
		class = "SUPPORT"
	} else if p.Role == auth.Restaurant && c.FullPath() == "/api/orders/:id/status" {
		class = "KITCHEN"
	}
	return l.check(c, class, p.ID.String())
}
