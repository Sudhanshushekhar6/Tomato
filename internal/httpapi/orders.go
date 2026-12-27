package httpapi

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/payments"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/Sudhanshushekhar6/Tomato/internal/support"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Services struct {
	Limits        *Limits
	Support       *support.Service
	Tracking      *tracking.Hub
	Dispatch      *dispatch.Service
	Presence      riders.Presence
	DB            *pgxpool.Pool
	Tokens        *auth.Tokens
	WebhookSecret []byte
}

func rawJSON(c *gin.Context) ([]byte, bool) {
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" || len(c.Request.Header.Values("Content-Type")) != 1 {
		fail(c, 415, "unsupported_media_type", "Expected application/json")
		return nil, false
	}
	body, err := io.ReadAll(c.Request.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		fail(c, 413, "body_too_large", "Request exceeds 64 KiB")
		return nil, false
	}
	if err != nil {
		fail(c, 400, "invalid_request", "Cannot read body")
		return nil, false
	}
	return body, true
}

func decode(c *gin.Context, dst any) bool {
	body, ok := rawJSON(c)
	if !ok {
		return false
	}
	if json.Unmarshal(body, dst, json.RejectUnknownMembers(true)) != nil {
		fail(c, 400, "invalid_request", "Invalid JSON command")
		return false
	}
	return true
}

type coordinates struct {
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

func (v coordinates) point() (riders.Point, bool) {
	if v.Lat == nil || v.Lng == nil {
		return riders.Point{}, false
	}
	p := riders.Point{Lat: *v.Lat, Lng: *v.Lng}
	return p, p.Valid()
}

func (s Services) registerOrders(r *gin.Engine) {
	service := orders.Service{DB: s.DB}
	provider := payments.Service{DB: s.DB, Secret: s.WebhookSecret}
	scope := Authorize(s.Tokens, s.DB, auth.Customer, auth.Restaurant, auth.Rider, auth.Admin)
	r.POST("/api/orders", Authorize(s.Tokens, s.DB, auth.Customer), func(c *gin.Context) {
		var req struct {
			Restaurant string      `json:"restaurant_id"`
			Total      int64       `json:"total"`
			Dropoff    coordinates `json:"dropoff"`
		}
		if !decode(c, &req) {
			return
		}
		keys := c.Request.Header.Values("Idempotency-Key")
		id, err := uuid.Parse(req.Restaurant)
		point, ok := req.Dropoff.point()
		if len(keys) != 1 || err != nil || len(req.Restaurant) != 36 || !ok {
			problem(c, orders.ErrInvalid)
			return
		}
		o, err := service.CreateOnce(c.Request.Context(), Principal(c), keys[0], orders.Create{Restaurant: id, Total: req.Total, Dropoff: point})
		if err != nil {
			problem(c, err)
			return
		}
		c.JSON(201, o)
	})
	r.GET("/api/orders/:id/track", Authorize(s.Tokens, s.DB, auth.Customer), func(c *gin.Context) {
		id, ok := PathID(c, "id")
		if !ok {
			return
		}
		var cursor string
		if values := c.Request.Header.Values("Last-Event-ID"); len(values) == 1 {
			cursor = values[0]
		}
		if err := s.Tracking.Stream(c.Request.Context(), c.Writer, Principal(c), id, cursor); err != nil && !c.Writer.Written() {
			problem(c, err)
		}
	})
	r.GET("/api/orders/:id", scope, func(c *gin.Context) {
		id, ok := PathID(c, "id")
		if !ok {
			return
		}
		o, err := service.Read(c.Request.Context(), Principal(c), id)
		if err != nil {
			problem(c, err)
			return
		}
		c.JSON(200, o)
	})
	r.POST("/api/orders/:id/status", scope, func(c *gin.Context) {
		id, ok := PathID(c, "id")
		var input struct {
			Status string         `json:"status"`
			Reason jsontext.Value `json:"reason"`
		}
		if !ok || !decode(c, &input) {
			return
		}
		change := orders.Change{Status: input.Status}
		if input.Reason != nil && (input.Status != "CANCELLED" || json.Unmarshal(input.Reason, &change.Reason) != nil) {
			problem(c, orders.ErrInvalid)
			return
		}
		o, err := service.Transition(c.Request.Context(), Principal(c), id, change, c.GetString("request_id"))
		if err != nil {
			problem(c, err)
			return
		}
		c.JSON(200, o)
	})
	r.POST("/api/payments/webhook", func(c *gin.Context) {
		body, ok := rawJSON(c)
		if !ok {
			return
		}
		if err := provider.Receive(c.Request.Context(), c.Request.Header.Values("X-Signature"), body); err != nil {
			problem(c, err)
			return
		}
		c.JSON(200, gin.H{"received": true})
	})
}
