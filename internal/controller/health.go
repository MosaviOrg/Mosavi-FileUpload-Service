package controller

import (
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type Health struct {
	fx.In

	HealthService *service.Health
	Route         *gin.RouterGroup `name:"api-file"`
}

func RegisterHealth(c Health) {
	c.Route.GET("/health", c.Health)
}

func (c *Health) Health(ctx *gin.Context) {
	apiCtx := apicontext.NewApiContext(ctx)
	if r, err := c.HealthService.HealthCheck(apiCtx); err != nil {
		response.Error(ctx, err)
	} else {
		response.Success(ctx, r, 0, "success")
	}
}
