package controller

import (
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type Monitor struct {
	fx.In

	MonitorService *service.MonitorService
	Route          *gin.RouterGroup `name:"api-file"`
}

func RegisterMonitor(c Monitor) {
	c.Route.GET("/monitor", c.Monitor)
}

func (c *Monitor) Monitor(ctx *gin.Context) {
	apiCtx := apicontext.NewApiContext(ctx)
	if r, err := c.MonitorService.MonitorSystem(apiCtx); err != nil {
		response.Error(ctx, err)
	} else {
		response.Success(ctx, r, 0, "success")
	}
}
