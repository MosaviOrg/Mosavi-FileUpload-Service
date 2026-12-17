package middlewares

import (
	"net/http"
	"sort"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Logger writes the access line of every request through the service logger: one line after the request, at DEBUG
// (the gateway keeps the access log of the public traffic), at INFO when the answer is a 5xx. Mount it after the
// requestid middleware so the line carries the request id.
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		c.Next()

		duration := time.Since(start)
		level := zapcore.DebugLevel
		if c.Writer.Status() >= http.StatusInternalServerError {
			level = zapcore.InfoLevel
		}
		log.Logger().Log(level, "request",
			zap.String("request_id", apicontext.RequestID(c)),
			zap.Int("status", c.Writer.Status()),
			zap.String("method", c.Request.Method),
			// Only the route template is logged (e.g. /api/v1/download/:pubkey/:secret/:fileHashWithExt), not the actual path:
			// the secret in a v1 download path is the download link signature, and the v2 download path is the s3Key; holding either allows downloading.
			zap.String("route", RouteLabel(c)),
			// Only the query parameter names are logged, not the values.
			zap.Strings("query_keys", queryKeys(c)),
			zap.Duration("elapsed", duration),
			zap.Int64("content_length", c.Request.ContentLength),
			zap.Int("response_bytes", c.Writer.Size()),
			zap.String("errors", c.Errors.ByType(gin.ErrorTypePrivate).String()),
		)
	}
}

// RouteLabel returns the matched route template; when no route matched (404, etc.) it returns "unmatched" and does not fall back to the actual path.
func RouteLabel(c *gin.Context) string {
	if p := c.FullPath(); p != "" {
		return p
	}
	return "unmatched"
}

// queryKeys returns the query parameter names (sorted), without values.
func queryKeys(c *gin.Context) []string {
	q := c.Request.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
