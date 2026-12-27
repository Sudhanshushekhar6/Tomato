package riders

import (
	"math"
	"testing"
	"time"
)

func TestLOC2Boundary(t *testing.T) {
	for age, want := range map[int64]time.Duration{-1: 0, 0: time.Minute, 59999: time.Millisecond, 60000: 0, 60001: 0} {
		if got := remaining(100000, 100000-age); got != want {
			t.Errorf("age %d got %s", age, got)
		}
	}
	if remaining(5000, 0) != 0 {
		t.Error("missing heartbeat")
	}
	for _, p := range []Point{{Lat: math.NaN()}, {Lng: math.Inf(1)}, {Lat: 85.05112879}, {Lng: -180.001}} {
		if p.Valid() {
			t.Error("invalid location")
		}
	}
	if !(Point{Lat: -85.05112878, Lng: 180}).Valid() {
		t.Error("boundary rejected")
	}
}
