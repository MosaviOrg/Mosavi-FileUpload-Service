package controller

import (
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type PresignedUpload struct {
	fx.In

	PresignedUploadService *service.PresignedUploadService
	RouteV2                *gin.RouterGroup `name:"api-file-v2"`
}

func RegisterPresignedUpload(c PresignedUpload) {
	c.RouteV2.POST("/upload/check", c.Check)
	c.RouteV2.POST("/upload/init", c.Init)
	c.RouteV2.POST("/upload/complete", c.Complete)
}

func (c *PresignedUpload) Check(ctx *gin.Context) {
	var r req.PresignedCheckRequest
	if err := ctx.ShouldBindJSON(&r); err != nil {
		log.Debugf("[PresignedUpload.Check] bad request body: request_id=%s, err=%v", apicontext.RequestID(ctx), err)
		response.Error(ctx, xerror.PresignedBadRequest)
		return
	}

	result, err := c.PresignedUploadService.Check(ctx.Request.Context(), r.FileID, ctx.GetHeader("Pubkey"))
	if err != nil {
		logPresignedFailure(ctx, "check", r.FileID, err)
		response.Error(ctx, err)
		return
	}
	log.Debugf("[PresignedUpload.Check] done: fileID=%s, exists=%v, s3Key=%s", log.FileID(r.FileID), result.Exists, log.RedactKey(result.S3Key))
	response.Success(ctx, result, 0, "success")
}

func (c *PresignedUpload) Init(ctx *gin.Context) {
	var r req.PresignedInitRequest
	if err := ctx.ShouldBindJSON(&r); err != nil {
		log.Debugf("[PresignedUpload.Init] bad request body: request_id=%s, err=%v", apicontext.RequestID(ctx), err)
		response.Error(ctx, xerror.PresignedBadRequest)
		return
	}

	result, err := c.PresignedUploadService.Init(ctx.Request.Context(), r.FileID, r.FileName, r.FileSize, r.ContentType, r.PartSize, ctx.GetHeader("Pubkey"))
	if err != nil {
		logPresignedFailure(ctx, "init", r.FileID, err)
		response.Error(ctx, err)
		return
	}
	// Ensure the slices serialize as [] instead of null when empty.
	if result.PresignedURLs == nil {
		result.PresignedURLs = []res.PresignedURLInfo{}
	}
	if result.CompletedParts == nil {
		result.CompletedParts = []int32{}
	}
	log.Debugf("[PresignedUpload.Init] done: fileID=%s, uploadID=%s, s3Key=%s, totalParts=%d, presignedURLs=%d, completedParts=%d",
		log.FileID(r.FileID), result.UploadID, log.RedactKey(result.S3Key), result.TotalParts, len(result.PresignedURLs), len(result.CompletedParts))
	response.Success(ctx, result, 0, "success")
}

func (c *PresignedUpload) Complete(ctx *gin.Context) {
	var r req.PresignedCompleteRequest
	if err := ctx.ShouldBindJSON(&r); err != nil {
		log.Debugf("[PresignedUpload.Complete] bad request body: request_id=%s, err=%v", apicontext.RequestID(ctx), err)
		response.Error(ctx, xerror.PresignedBadRequest)
		return
	}

	result, err := c.PresignedUploadService.Complete(ctx.Request.Context(), r.FileID, ctx.GetHeader("Pubkey"))
	if err != nil {
		logPresignedFailure(ctx, "complete", r.FileID, err)
		response.Error(ctx, err)
		return
	}
	log.Debugf("[PresignedUpload.Complete] done: fileID=%s, s3Key=%s", log.FileID(r.FileID), log.RedactKey(result.S3Key))
	response.Success(ctx, result, 0, "success")
}

// presignedFailureLevel is the level a failed presigned-upload request is logged at: DEBUG when the request itself is
// the cause (refused with a 47xx code, a file that already exists, missing parts, a client that went away), ERROR for
// everything else (DynamoDB / S3 failures, unexpected states).
func presignedFailureLevel(err error) zapcore.Level {
	if service.IsPresignedClientError(err) {
		return zapcore.DebugLevel
	}
	return zapcore.ErrorLevel
}

// logPresignedFailure is the one log line of a failed presigned-upload request (the service returns its errors with the
// failed step and does not log them).
func logPresignedFailure(ctx *gin.Context, op, fileID string, err error) {
	s := log.Logger().WithOptions(zap.AddCallerSkip(1)).Sugar()
	if presignedFailureLevel(err) == zapcore.DebugLevel {
		s.Debugf("[PresignedUpload] %s refused: fileID=%s, request_id=%s, reason=%s", op, log.FileID(fileID), apicontext.RequestID(ctx), log.SafeErr(err))
		return
	}
	s.Errorf("[PresignedUpload] %s failed: fileID=%s, request_id=%s, err=%s", op, log.FileID(fileID), apicontext.RequestID(ctx), log.SafeErr(err))
}
