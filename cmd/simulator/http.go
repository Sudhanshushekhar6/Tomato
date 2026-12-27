package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
)

type order struct {
	ID, Status string
	Total      int
}

func (d *driver) problem(label string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Errors[label]++
}
func (d *driver) record(stage string, now time.Time) {
	update := func(v *counts) {
		switch stage {
		case "create":
			v.Created++
		case "accept":
			v.Assigned++
		case "DELIVERED":
			v.Delivered++
		}
	}
	update(&d.Final)
	if now.Sub(d.start) <= d.Duration {
		update(&d.Window)
	}
}

func (d *driver) call(ctx context.Context, stage, path, token, key string, body any, dst any, want int) bool {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()
	method := "GET"
	var raw []byte
	if body != nil {
		method = "POST"
		if stage != "accept" {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				d.problem("encode")
				return false
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, d.Base+path, bytes.NewReader(raw))
	if err != nil {
		d.problem("request")
		return false
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if len(raw) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if stage == "pay" {
		stamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(os.Getenv("PAYMENT_WEBHOOK_SECRET")))
		mac.Write([]byte(stamp + "."))
		mac.Write(raw)
		req.Header.Set("X-Signature", fmt.Sprintf("t=%s,v1=%x", stamp, mac.Sum(nil)))
	}
	res, err := d.client.Do(req)
	code := 0
	if err == nil {
		code = res.StatusCode
		var data []byte
		data, err = io.ReadAll(io.LimitReader(res.Body, 4<<20))
		res.Body.Close()
		if err == nil && code == want && dst != nil {
			err = json.Unmarshal(data, dst)
		}
	}
	if ctx.Err() == context.Canceled {
		return false
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Requests++
	d.observe("api", now.Sub(start))
	d.observe(stage, now.Sub(start))
	if err != nil || code != want {
		d.Failures++
		d.Errors[fmt.Sprintf("%s HTTP %d", stage, code)]++
		if stage == "ownership" && code == 200 {
			d.Violations["unauthorized"]++
		}
		return false
	}
	d.record(stage, now)
	return true
}

func (d *driver) provision(ctx context.Context) bool {
	body := map[string]any{"riders": d.config.Riders, "customers": d.config.Customers, "restaurants": d.config.Restaurants, "rider_capacity": d.Capacity, "near": map[string]float64{"lat": 12.97, "lng": 77.59}}
	return d.call(ctx, "actors", "/api/eval/actors", "", "", body, &d.Response, 200) && len(d.Response.Customers) == d.config.Customers && len(d.Response.Riders) == d.config.Riders && len(d.Response.Restaurants) == d.config.Restaurants
}

func (d *driver) checkout(ctx context.Context, i int, lat, lng float64) {
	c := d.Response.Customers[i%d.config.Customers]
	r := d.Response.Restaurants[i%d.config.Restaurants]
	body := map[string]any{"restaurant_id": r.ID, "dropoff": map[string]float64{"lat": lat, "lng": lng}, "total": 100}
	var o order
	key := fmt.Sprintf("%s-%d", d.runID, i)
	if !d.call(ctx, "create", "/api/orders", c.Token, key, body, &o, 201) {
		return
	}
	if o.ID == "" || o.Status != "PLACED" || o.Total != 100 {
		d.problem("order contract")
		return
	}
	d.mu.Lock()
	if d.known[o.ID] {
		d.Violations["duplicate order"]++
	}
	d.known[o.ID] = true
	d.mu.Unlock()
	if d.Duplicate {
		var repeated order
		if !d.call(ctx, "replay", "/api/orders", c.Token, key, body, &repeated, 201) || o != repeated {
			d.problem("idempotency")
			return
		}
	}
	if i == 0 && d.config.Customers > 1 {
		d.call(ctx, "ownership", "/api/orders/"+o.ID, d.Response.Customers[1].Token, "", nil, nil, 404)
	}
	if (i/d.Sample)%d.Sample == i%d.Sample {
		d.track(ctx, c.Token, o.ID)
	}
	payment := map[string]any{"id": key, "type": "payment.succeeded", "data": map[string]any{"order_id": o.ID, "amount": o.Total}}
	var receipt struct{ Received bool }
	if !d.call(ctx, "pay", "/api/payments/webhook", "", "", payment, &receipt, 200) || !receipt.Received {
		d.problem("payment")
		return
	}
	if d.change(ctx, o.ID, r.Token, "ACCEPTED") {
		d.change(ctx, o.ID, r.Token, "READY")
	}
}
func (d *driver) change(ctx context.Context, id, token, status string) bool {
	var result order
	if !d.call(ctx, status, "/api/orders/"+id+"/status", token, "", map[string]string{"status": status}, &result, 200) {
		return false
	}
	if result.ID != id || result.Status != status || result.Total != 100 {
		d.problem("status contract")
		return false
	}
	return true
}

type offer struct {
	ID    string `json:"offer_id"`
	Order string `json:"order_id"`
}

func (d *driver) rider(ctx context.Context, r eval.Actor, i int, rng *rand.Rand) {
	path := "/api/riders/" + r.ID.String()
	phase := rng.Float64() * 2 * math.Pi
	ping := func() {
		phase += .2
		d.call(ctx, "location", path+"/location", r.Token, "", map[string]float64{"lat": 12.97 + .002*math.Cos(phase), "lng": 77.59 + .002*math.Sin(phase)}, nil, 204)
	}
	// Independent ping and offer schedules keep a delayed accept from silencing GPS.
	d.wg.Go(func() {
		if !sleep(ctx, d.Ping*time.Duration(i)/time.Duration(d.config.Riders)) {
			return
		}
		ticker := time.NewTicker(d.Ping)
		defer ticker.Stop()
		for {
			ping()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	if !sleep(ctx, d.Poll*time.Duration(i)/time.Duration(d.config.Riders)) {
		return
	}
	ticker := time.NewTicker(d.Poll)
	defer ticker.Stop()
	ignored := map[string]bool{}
	for ctx.Err() == nil {
		var list struct{ Offers []offer }
		if d.call(ctx, "poll", path+"/offers", r.Token, "", nil, &list, 200) {
			for _, f := range list.Offers {
				if ignored[f.ID] {
					continue
				}
				d.mu.Lock()
				known := d.known[f.Order]
				d.mu.Unlock()
				if !known {
					d.problem("unexpected order")
					continue
				}
				ignored[f.ID] = true
				if rng.Float64() >= d.Accept {
					d.mu.Lock()
					d.Ignored++
					d.mu.Unlock()
					continue
				}
				var o order
				if !d.call(ctx, "accept", path+"/offers/"+f.ID+"/accept", r.Token, "", struct{}{}, &o, 200) {
					continue
				}
				if o.ID != f.Order || o.Status != "READY" || o.Total != 100 {
					d.problem("acceptance contract")
					continue
				}
				d.mu.Lock()
				if d.assigned[o.ID] != "" {
					d.Violations["duplicate assignment"]++
				}
				d.assigned[o.ID] = r.ID.String()
				d.mu.Unlock()
				d.wg.Go(func() {
					if sleep(ctx, d.Pickup) && d.change(ctx, o.ID, r.Token, "PICKED_UP") && sleep(ctx, d.Delivery) {
						d.change(ctx, o.ID, r.Token, "DELIVERED")
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *driver) track(ctx context.Context, token, id string) {
	select {
	case d.streams <- struct{}{}:
	default:
		return
	}
	req, err := http.NewRequestWithContext(ctx, "GET", d.Base+"/api/orders/"+id+"/track", nil)
	if err != nil {
		<-d.streams
		d.problem("SSE request")
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := d.client.Do(req)
	if err != nil || res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		if res != nil {
			res.Body.Close()
		}
		<-d.streams
		d.problem("SSE connect")
		return
	}
	d.mu.Lock()
	d.StreamsStarted++
	d.mu.Unlock()
	d.wg.Go(func() {
		defer func() { <-d.streams }()
		defer res.Body.Close()
		scanner := bufio.NewScanner(res.Body)
		version, last := 0, 0
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "id: ") {
				version, _ = strconv.Atoi(line[4:])
			}
			if version == 0 || !strings.HasPrefix(line, "data: ") {
				continue
			}
			var v order
			if json.Unmarshal([]byte(line[6:]), &v) != nil || v.ID != id || v.Total != 100 || version != last+1 {
				d.problem("SSE gap")
				return
			}
			d.mu.Lock()
			d.received[event{id, version}] = time.Now()
			terminal := v.Status == "DELIVERED"
			if terminal {
				d.Tracked++
			}
			d.mu.Unlock()
			if terminal {
				return
			}
			last, version = version, 0
		}
		d.problem("SSE closed early")
	})
}
