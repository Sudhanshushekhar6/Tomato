package httpapi

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/Sudhanshushekhar6/Tomato/internal/eval"
	"github.com/gin-gonic/gin"
)

//go:embed openapi.json
var spec []byte

//go:embed docs.html
var docs []byte

func New(log *slog.Logger, ready func(context.Context) bool, fixtures *eval.Service, services Services) *gin.Engine {
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.HandleMethodNotAllowed = true
	_ = r.SetTrustedProxies(nil)
	r.Use(requests(log))
	r.NoRoute(func(c *gin.Context) {
		fail(c, http.StatusNotFound, "not_found", "Resource not found")
	})
	r.NoMethod(func(c *gin.Context) {
		fail(c, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
	})
	r.GET("/livez", func(c *gin.Context) {
		if services.Dispatch != nil && !services.Dispatch.Healthy() {
			fail(c, 503, "not_live", "Worker stopped")
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	r.GET("/readyz", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if !ready(ctx) {
			fail(c, http.StatusServiceUnavailable, "not_ready", "Service unavailable")
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})
	if services.Limits != nil {
		r.Use(services.Limits.middleware)
	}
	services.registerOrders(r)
	services.registerLocation(r)
	services.registerOffers(r)
	services.registerSupport(r)
	document := spec
	if fixtures != nil {
		r.POST("/api/eval/actors", createActors(fixtures))
	} else {
		var doc map[string]any
		if err := json.Unmarshal(spec, &doc); err != nil {
			panic(err)
		}
		delete(doc["paths"].(map[string]any), "/api/eval/actors")
		document, _ = json.Marshal(doc)
	}
	r.GET("/openapi.json", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", document)
	})
	r.GET("/docs", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", docs)
	})
	return r
}

func fail(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{
		"code": code, "message": message, "request_id": c.GetString("request_id"),
	}})
}

// Generate our own IDs. Never log client headers, raw URLs, bodies or panic values.
func requests(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		var id [16]byte
		rand.Read(id[:])
		requestID := hex.EncodeToString(id[:])
		c.Set("request_id", requestID)
		c.Header("X-Request-ID", requestID)
		defer func() {
			level := slog.LevelInfo
			panicked := recover() != nil
			committed := c.Writer.Written()
			if panicked && !committed {
				fail(c, http.StatusInternalServerError, "internal_error", "Internal server error")
			}
			if panicked || c.Writer.Status() >= 500 {
				level = slog.LevelError
			}
			log.Log(c.Request.Context(), level, "request", "request_id", requestID,
				"operation", c.FullPath(), "status", c.Writer.Status(), "panic", panicked,
				"duration_ms", time.Since(start).Milliseconds())
			if panicked && committed {
				// Stop the transport without appending JSON to a partial response.
				panic(http.ErrAbortHandler)
			}
		}()
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		c.Next()
	}
}
