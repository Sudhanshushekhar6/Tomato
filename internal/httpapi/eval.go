package httpapi

import (
	"encoding/json/v2"
	"net/http"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/gin-gonic/gin"
)

func createActors(s *eval.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		body, ok := rawJSON(c)
		if !ok {
			return
		}
		var req struct {
			Riders      *int `json:"riders"`
			Restaurants *int `json:"restaurants"`
			Customers   *int `json:"customers"`
			Capacity    *int `json:"rider_capacity"`
			Near        struct {
				Lat *float64 `json:"lat"`
				Lng *float64 `json:"lng"`
			} `json:"near"`
		}
		// v2 rejects duplicate keys, case aliases, invalid UTF-8 and trailing data.
		if json.Unmarshal(body, &req, json.RejectUnknownMembers(true)) != nil ||
			req.Riders == nil || req.Restaurants == nil || req.Customers == nil || req.Capacity == nil ||
			req.Near.Lat == nil || req.Near.Lng == nil {
			problem(c, eval.ErrInvalid)
			return
		}
		resp, err := s.Create(c.Request.Context(), eval.Request{
			Riders: *req.Riders, Restaurants: *req.Restaurants, Customers: *req.Customers, Capacity: *req.Capacity,
			Near: riders.Point{Lat: *req.Near.Lat, Lng: *req.Near.Lng},
		})
		if err != nil {
			problem(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}
