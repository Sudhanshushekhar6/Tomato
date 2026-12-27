package orders

import (
	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/google/uuid"
	"testing"
)

func TestORD2Matrix(t *testing.T) {
	states := []string{"PLACED", "ACCEPTED", "READY", "PICKED_UP", "DELIVERED", "CANCELLED"}
	for role, edges := range map[auth.Role]map[string]bool{
		auth.Customer:   {"PLACED/CANCELLED": true},
		auth.Restaurant: {"PLACED/ACCEPTED": true, "ACCEPTED/READY": true, "PLACED/CANCELLED": true, "ACCEPTED/CANCELLED": true},
		auth.Admin:      {"PLACED/CANCELLED": true, "ACCEPTED/CANCELLED": true, "READY/CANCELLED": true},
		auth.Rider:      {"READY/PICKED_UP": true, "PICKED_UP/DELIVERED": true},
	} {
		p := auth.Principal{ID: uuid.New(), Role: role, Version: 1}
		for _, from := range states {
			for _, to := range states {
				c := Change{Status: to}
				if to == "CANCELLED" {
					c.Reason = "changed plans"
				}
				if (c.validate(p) == nil && allowed(from, to, role)) != edges[from+"/"+to] {
					t.Errorf("%s %s -> %s", role, from, to)
				}
			}
		}
	}
}
