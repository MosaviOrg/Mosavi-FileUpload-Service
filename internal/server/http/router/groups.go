package router

import (
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/server/http/middlewares"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type RouteGroups struct {
	fx.Out

	FileV1   *gin.RouterGroup `name:"api-file"`
	FileV2   *gin.RouterGroup `name:"api-file-v2"`
	Internal *gin.RouterGroup `name:"internal"`
}

func CreateGroups(engine *gin.Engine) RouteGroups {
	return RouteGroups{
		FileV1:   engine.Group("/api/v1"),
		FileV2:   engine.Group("/api/v2"),
		Internal: engine.Group("/api/v2/internal", middlewares.InternalOnly()),
	}
}
