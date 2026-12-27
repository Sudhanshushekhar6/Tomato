package httpapi

import (
	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/riders"
	"github.com/gin-gonic/gin"
)

func (s Services) registerLocation(r *gin.Engine) {
	r.POST("/api/riders/:id/location", Authorize(s.Tokens, s.DB, auth.Rider), func(c *gin.Context) {
		id, ok := PathID(c, "id")
		if !ok {
			s.Presence.Invalid()
			return
		}
		if err := Principal(c).CheckRider(id); err != nil {
			problem(c, err)
			return
		}
		var req coordinates
		if !decode(c, &req) {
			s.Presence.Invalid()
			return
		}
		point, ok := req.point()
		if !ok {
			s.Presence.Invalid()
			fail(c, 400, "invalid_request", "Valid latitude and longitude required")
			return
		}
		if err := s.Presence.Record(c.Request.Context(), []riders.Ping{{Rider: id, Point: point}}); err != nil {
			problem(c, err)
			return
		}
		c.Status(204)
	})
}
