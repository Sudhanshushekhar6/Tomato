// Command simulator drives an isolated Tomato HTTP deployment. Optional SQL
// access is used exclusively for read-only invariant and timing checks.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type config struct {
	Base                                                               string `json:"-"`
	Seed                                                               uint64
	Customers, Restaurants, Riders, Capacity, Orders, Tracking, Sample int
	Duration, Ping, Poll, Timeout, Drain, Pickup, Delivery             time.Duration
	Rate, Accept, Offline                                              float64
	Burst, Duplicate                                                   bool
}

func main() {
	var c config
	flag.StringVar(&c.Base, "base", "http://127.0.0.1:8080", "isolated API URL")
	flag.Uint64Var(&c.Seed, "seed", 42, "workload seed")
	flag.IntVar(&c.Customers, "customers", 10, "customer count")
	flag.IntVar(&c.Restaurants, "restaurants", 1, "restaurant count")
	flag.IntVar(&c.Riders, "riders", 100, "moving fleet size")
	flag.IntVar(&c.Capacity, "capacity", 2, "slots per rider")
	flag.IntVar(&c.Orders, "orders", 300, "checkout count")
	flag.IntVar(&c.Tracking, "tracking", 30, "maximum simultaneous SSE subscriptions")
	flag.IntVar(&c.Sample, "sample", 10, "track one in N orders")
	flag.DurationVar(&c.Duration, "duration", 120*time.Second, "measurement window")
	flag.DurationVar(&c.Ping, "ping", 5*time.Second, "location interval")
	flag.DurationVar(&c.Poll, "poll", 400*time.Millisecond, "offer polling interval")
	flag.DurationVar(&c.Timeout, "timeout", 5*time.Second, "HTTP request timeout")
	flag.DurationVar(&c.Drain, "drain", 60*time.Second, "maximum drain after window")
	flag.DurationVar(&c.Pickup, "pickup", 150*time.Millisecond, "time from acceptance to pickup")
	flag.DurationVar(&c.Delivery, "delivery", 400*time.Millisecond, "time from pickup to delivery")
	flag.Float64Var(&c.Rate, "rate", 0, "orders/s, zero spreads orders over duration")
	flag.Float64Var(&c.Accept, "accept", 1, "acceptance probability per offer")
	flag.Float64Var(&c.Offline, "offline", 0, "fraction of riders that stop after seeding")
	flag.BoolVar(&c.Burst, "burst", false, "release all checkouts together")
	flag.BoolVar(&c.Duplicate, "duplicate", false, "repeat idempotent creates")
	out := flag.String("out", "", "JSON report file, otherwise stdout")
	flag.Parse()
	c.Base = strings.TrimRight(c.Base, "/")
	if !c.valid() || os.Getenv("PAYMENT_WEBHOOK_SECRET") == "" {
		fmt.Fprintln(os.Stderr, "Invalid workload flags or missing PAYMENT_WEBHOOK_SECRET")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	result, ok := run(ctx, c)
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		os.Exit(2)
	}
	if *out == "" {
		fmt.Println(string(data))
	} else if os.WriteFile(*out, append(data, '\n'), 0600) != nil {
		fmt.Fprintln(os.Stderr, "cannot save report")
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "window created/assigned/delivered %v, final %v, failures %d, violations %v, assignment ms %v\n", result.Window, result.Final, result.Failures, result.Violations, result.LatencyMS["assignment"])
	if !ok {
		os.Exit(1)
	}
}

func (c config) valid() bool {
	u, err := url.Parse(c.Base)
	return err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) &&
		c.Orders > 0 && c.Orders <= 10000 && c.Customers > 0 && c.Riders > 0 && c.Restaurants > 0 && c.Customers <= 1000 && c.Riders <= 1000 && c.Restaurants <= 1000 && c.Capacity > 0 && c.Capacity <= 100 &&
		c.Duration > 0 && c.Duration <= 45*time.Minute && c.Drain > 0 && c.Drain <= 10*time.Minute && c.Tracking >= 0 && c.Tracking <= 1000 && c.Sample > 0 && c.Timeout > 0 && c.Poll >= 50*time.Millisecond && c.Ping >= 100*time.Millisecond && c.Pickup >= 0 && c.Delivery >= 0 && c.Rate >= 0 && c.Rate <= 10000 && c.Accept >= 0 && c.Accept <= 1 && c.Offline >= 0 && c.Offline <= 1
}

type driver struct {
	config
	eval.Response
	client *http.Client
	runID  string
	start  time.Time
	mu     sync.Mutex
	report
	samples  map[string][]float64
	received map[event]time.Time
	assigned map[string]string
	known    map[string]bool
	streams  chan struct{}
	wg       sync.WaitGroup
}
type event struct {
	id      string
	version int
}

func run(parent context.Context, c config) (report, bool) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 256
	tr.MaxIdleConnsPerHost = 256
	tr.ResponseHeaderTimeout = c.Timeout
	defer tr.CloseIdleConnections()
	d := &driver{config: c, client: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, runID: uuid.NewString(), streams: make(chan struct{}, c.Tracking), samples: map[string][]float64{}, received: map[event]time.Time{}, assigned: map[string]string{}, known: map[string]bool{}}
	d.Config = c
	d.Errors = map[string]int{}
	d.Violations = map[string]int{}
	d.LatencyMS = map[string]percentiles{}
	if !d.provision(parent) {
		d.Errors["provision"]++
		return d.report, false
	}
	var db *pgx.Conn
	if raw := os.Getenv("SIM_DATABASE_URL"); raw != "" {
		conn, err := openAudit(parent, raw)
		if err != nil {
			d.Errors["audit connection"]++
			return d.report, false
		}
		db = conn
		defer db.Close(context.Background())
		if err = db.QueryRow(parent, "SELECT clock_timestamp()").Scan(&d.dbStart); err != nil {
			d.Errors["clock"]++
			return d.report, false
		}
	}
	d.start = time.Now()
	ctx, cancel := context.WithTimeout(parent, c.Duration+c.Drain)
	defer cancel()
	for i, r := range d.Response.Riders {
		rng := rand.New(rand.NewPCG(c.Seed, uint64(i+1)))
		if rng.Float64() < c.Offline {
			d.OfflineRiders++
			continue
		}
		d.wg.Go(func() { d.rider(ctx, r, i, rng) })
	}
	interval := c.Duration / time.Duration(c.Orders)
	if c.Rate > 0 {
		interval = time.Duration(math.Min(float64(c.Duration+c.Drain), float64(time.Second)/c.Rate))
	}
	if c.Burst {
		interval = 0
	}
	slots := make(chan struct{}, 16)
	d.wg.Go(func() {
		rng := rand.New(rand.NewPCG(c.Seed, 0))
		for i := range c.Orders {
			if !sleep(ctx, time.Until(d.start.Add(time.Duration(i)*interval))) {
				return
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			lat, lng := 12.977+rng.Float64()*.004, 77.597+rng.Float64()*.004
			d.wg.Go(func() { defer func() { <-slots }(); d.checkout(ctx, i, lat, lng) })
		}
	})
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	next := d.start.Add(2 * time.Second)
	for ctx.Err() == nil {
		<-tick.C
		if db != nil && time.Now().After(next) {
			d.audit(ctx, db, false)
			next = time.Now().Add(3 * time.Second)
		}
		d.mu.Lock()
		done := d.Final.Delivered == c.Orders && len(d.streams) == 0
		d.mu.Unlock()
		if done && time.Since(d.start) >= c.Duration {
			break
		}
	}
	cancel()
	d.wg.Wait()
	d.ElapsedMS = time.Since(d.start).Milliseconds()
	if db != nil {
		d.audit(parent, db, true)
	}
	d.Pending = c.Orders - d.Final.Delivered
	for k, v := range d.samples {
		d.LatencyMS[k] = quantiles(v)
	}
	return d.report, d.Pending == 0 && d.Final.Created == c.Orders && d.Final.Assigned == c.Orders && d.Failures == 0 && len(d.Violations) == 0 && len(d.Errors) == 0 && d.Tracked == d.StreamsStarted
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
