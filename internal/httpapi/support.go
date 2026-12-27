package httpapi

import (
	"errors"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/support"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func (s Services) registerSupport(r *gin.Engine) {
	r.POST("/api/support/ask", Authorize(s.Tokens, s.DB, auth.Customer), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		var req struct {
			Order    string `json:"order_id"`
			Question string `json:"question"`
		}
		if !decode(c, &req) {
			return
		}
		id, err := uuid.Parse(req.Order)
		if len(req.Order) != 36 || err != nil || id == uuid.Nil {
			fail(c, 400, "invalid_request", "Invalid order ID")
			return
		}
		answer, err := s.Support.Ask(c.Request.Context(), Principal(c), id, req.Question)
		if errors.Is(err, support.ErrInvalid) {
			fail(c, 400, "invalid_request", "Expected a question of 1 to 1000 characters")
			return
		}
		if err != nil {
			problem(c, err)
			return
		}
		c.JSON(200, answer)
	})
}
