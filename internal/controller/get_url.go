package controller

import (
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type GetFileUrl struct {
	fx.In

	GetFileUrlService *service.GetFileUrlService
	Route             *gin.RouterGroup `name:"api-file"`
}

func RegisterGetFileUrl(c GetFileUrl) {
	c.Route.GET("/upload", c.GetFileUrl)
}

func (c *GetFileUrl) GetFileUrl(ctx *gin.Context) {
	filePath := ctx.Query("filePath")
	fileHash := ctx.Query("fileHash")
	if fileHash == "" && filePath == "" {
		response.Error(ctx, xerror.InvalidRequestHeaderError)
		return
	}
	pubkey := ctx.GetHeader("Pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.InvalidRequestHeaderError)
		return
	}

	apiCtx := apicontext.NewApiContext(ctx)

	if r, c, err := c.GetFileUrlService.GetFileUrl(apiCtx, filePath, fileHash, pubkey); err != nil {
		response.Error(ctx, err)
		return
	} else {
		var msg string
		if c == 0 {
			msg = "getFileUrlSuccess"
		}
		response.Success(ctx, r, 0, msg)
		return
	}
}
