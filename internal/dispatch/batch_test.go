package dispatch

import (
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"testing"
)

func TestBAT1Detour(t *testing.T) {
	origin := riders.Point{}
	a, b := riders.Point{Lat: .01}, riders.Point{Lat: .005}
	if reverse, ok := plan(origin, a, b, 20); !reverse || !ok {
		t.Fatal("closer stop should be first")
	}
	// Similar direction but too much extra travel at low speed.
	if _, ok := plan(origin, a, riders.Point{Lat: .01, Lng: .007}, 5); ok {
		t.Fatal("excessive detour")
	}
	if _, ok := plan(origin, a, riders.Point{Lat: .04}, 200); ok {
		t.Fatal("distant destination")
	}
}
