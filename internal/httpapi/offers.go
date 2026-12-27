package httpapi

import (
	"errors"
	"io"
	"net/http"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/dispatch"
	"github.com/gin-gonic/gin"
)

func (s Services) registerOffers(r *gin.Engine) {
	onlyRider := Authorize(s.Tokens, s.DB, auth.Rider)
	r.GET("/api/riders/:id/offers", onlyRider, func(c *gin.Context) {
		id, ok := PathID(c, "id")
		if !ok {
			return
		}
		offers, err := s.Dispatch.Offers(c.Request.Context(), Principal(c), id)
		if err != nil {
			problem(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, gin.H{"offers": offers})
	})
	r.POST("/api/riders/:id/offers/:offerId/accept", onlyRider, func(c *gin.Context) {
		rider, ok := PathID(c, "id")
		if !ok {
			return
		}
		offer, ok := PathID(c, "offerId")
		if !ok {
			return
		}
		n, err := io.Copy(io.Discard, c.Request.Body)
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			fail(c, 413, "body_too_large", "Request exceeds 64 KiB")
			return
		}
		if n != 0 || err != nil {
			fail(c, 400, "invalid_request", "Expected empty body")
			return
		}
		o, err := s.Dispatch.Accept(c.Request.Context(), Principal(c), rider, offer)
		if errors.Is(err, dispatch.ErrUnavailable) {
			fail(c, 409, "offer_unavailable", "Offer is no longer eligible")
			return
		}
		if err != nil {
			problem(c, err)
			return
		}
		c.JSON(200, o)
	})
}
