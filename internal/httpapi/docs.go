package httpapi

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed docs.html ui/*.js ui/*.css ui/vendor/*.js ui/vendor/*.css
var reference embed.FS

// Serve a fixed set of subresources on the existing documentation route.
// The evaluation switch is the same one that registers /api/eval/actors.
func documentation(evaluation bool) gin.HandlerFunc {
	var page bytes.Buffer
	t := template.Must(template.ParseFS(reference, "docs.html"))
	if err := t.Execute(&page, evaluation); err != nil {
		panic(err)
	}
	assets := map[string]string{
		"swagger-ui-bundle.js": "ui/vendor/swagger-ui-bundle.js",
		"swagger-ui.css":       "ui/vendor/swagger-ui.css",
		"console.css":          "ui/console.css",
		"console.js":           "ui/console.js",
		"tracking.js":          "ui/tracking.js",
	}
	if evaluation {
		assets["assessment.js"] = "ui/assessment.js"
	}
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		name := c.Query("asset")
		if name == "" {
			c.Data(http.StatusOK, "text/html; charset=utf-8", page.Bytes())
			return
		}
		path, ok := assets[name]
		if !ok {
			fail(c, http.StatusNotFound, "not_found", "Resource not found")
			return
		}
		http.ServeFileFS(c.Writer, c.Request, reference, path)
	}
}
