package http

import (
	"net/http"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/server/http/middlewares"
	"github.com/gin-contrib/cors"
	"github.com/gin-contrib/requestid"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func Create(config config.Env) *gin.Engine {
	corsConfig := cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Authorization", "Origin", "Content-Type", "Accept", "Pubkey", "X-Custom-Header"},
		ExposeHeaders:    []string{"Content-Length", "Content-Disposition"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	})

	gin.SetMode(config.Basic.Env)
	// gin.Default() is not used: its built-in gin.Logger() writes the full path (including the v1 download link signature / v2 s3Key) and query to stdout.
	// Access logs are written only by middlewares.Logger() (which records only the route template).
	engine := gin.New()
	// gin.Recovery() is not used: on panic it dumps the request headers (Authorization, Cookie, forwarded IPs). Only the
	// panic value, the route template, the request id and the stack are logged.
	engine.Use(gin.CustomRecoveryWithWriter(nil, recoverPanic))
	// requestid before the access log, so that the access line and every handler line can carry the request id.
	engine.Use(requestid.New())
	engine.Use(middlewares.Logger())
	engine.Use(corsConfig)

	engine.GET("/health", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})
	return engine
}

// recoverPanic answers 500 for a request whose handler panicked and logs the panic once at ERROR with its stack.
func recoverPanic(c *gin.Context, recovered interface{}) {
	log.Recovered("panic recovered in HTTP handler", recovered,
		zap.String("route", middlewares.RouteLabel(c)),
		zap.String("request_id", apicontext.RequestID(c)),
	)
	c.AbortWithStatus(http.StatusInternalServerError)
}
