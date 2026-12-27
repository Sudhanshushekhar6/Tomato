package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/payments"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func problem(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrUnauthorized):
		c.Header("WWW-Authenticate", "Bearer")
		fail(c, 401, "unauthorized", "Valid bearer credentials required")
	case errors.Is(err, auth.ErrForbidden):
		fail(c, 403, "forbidden", "Role not permitted")
	case errors.Is(err, auth.ErrNotFound):
		fail(c, 404, "not_found", "Resource not found")
	case errors.Is(err, payments.ErrSignature):
		fail(c, 401, "invalid_signature", "Valid payment signature required")
	case errors.Is(err, payments.ErrInvalid), errors.Is(err, orders.ErrInvalid):
		fail(c, 400, "invalid_request", "Invalid command")
	case errors.Is(err, payments.ErrAmount):
		fail(c, 409, "amount_mismatch", "Payment does not match total")
	case errors.Is(err, payments.ErrReplay):
		fail(c, 409, "payment_replay", "Payment already recorded")
	case errors.Is(err, orders.ErrKey):
		fail(c, 409, "key_reused", "Key already used for another request")
	case errors.Is(err, orders.ErrUnpaid):
		fail(c, 409, "payment_required", "Verified payment required")
	case errors.Is(err, orders.ErrTransition):
		fail(c, 409, "illegal_transition", "Transition is not allowed")
	case errors.Is(err, eval.ErrInvalid):
		fail(c, 400, "invalid_request", "Invalid actor request")
	default:
		fail(c, 503, "unavailable", "Service unavailable")
	}
}

func Authorize(tokens *auth.Tokens, db auth.Querier, roles ...auth.Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		headers := c.Request.Header.Values("Authorization")
		if len(headers) != 1 {
			if allowedRequest(c, auth.Principal{}) {
				problem(c, auth.ErrUnauthorized)
			}
			return
		}
		scheme, raw, ok := strings.Cut(headers[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" || strings.ContainsAny(raw, " \r\n\t,") {
			if allowedRequest(c, auth.Principal{}) {
				problem(c, auth.ErrUnauthorized)
			}
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		p, err := tokens.Authenticate(ctx, db, raw)
		cancel()
		if err == nil {
			err = p.Require(roles...)
		}
		if err != nil {
			if allowedRequest(c, auth.Principal{}) {
				problem(c, err)
			}
			return
		}
		if !allowedRequest(c, p) {
			return
		}
		c.Set("principal", p)
		c.Next()
	}
}

func Principal(c *gin.Context) auth.Principal {
	return c.MustGet("principal").(auth.Principal)
}

// PathID accepts the canonical hyphenated form only.
func PathID(c *gin.Context, name string) (uuid.UUID, bool) {
	raw := c.Param(name)
	id, err := uuid.Parse(raw)
	if err != nil || len(raw) != 36 || id == uuid.Nil {
		fail(c, http.StatusBadRequest, "invalid_id", "Invalid resource ID")
		return uuid.Nil, false
	}
	return id, true
}
