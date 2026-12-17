package controller

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/downloadguard"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/encrypt"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type DownloadFile struct {
	fx.In

	Config   config.Env
	Route    *gin.RouterGroup `name:"api-file"`
	RouteV2  *gin.RouterGroup `name:"api-file-v2"`
	Internal *gin.RouterGroup `name:"internal"`

	DownloadService *service.DownloadService
	Guard           *downloadguard.Guard
}

func RegisterDownloadFile(c DownloadFile) {
	// The public download routes use rate limiting / miss banning (when [DownloadGuard] Enabled=false the request is passed straight through).
	// Internal routes (/api/v2/internal) do not use it.
	// The v1 gateway does not verify signatures: counted by the trusted IP header only (not counted when unset); the v2 gateway verifies signatures: counted by Pubkey (+ IP). Counters / bans of the two do not affect each other.
	guardV1 := c.Guard.Middleware(downloadguard.RouteV1)
	guardV2 := c.Guard.Middleware(downloadguard.RouteV2)
	c.Route.GET("/download/:pubkey/:secret/:fileHashWithExt", guardV1, c.DownloadFile)
	c.Route.HEAD("/download/:pubkey/:secret/:fileHashWithExt", guardV1, c.DownloadFileHead)
	c.Route.GET("/download/info", c.GetFileInfoByHash)

	// Download directly from the presigned-upload S3 bucket
	c.RouteV2.GET("/download/*path", guardV2, c.DownloadPresignedFile)
	c.RouteV2.HEAD("/download/*path", guardV2, c.DownloadPresignedFileHead)

	// Internal-only download entry: mounted under /api/v2/internal and guarded by the InternalOnly middleware,
	// which requires the caller IP to be in an RFC1918 private range; callers connect through the internal load balancer directly,
	// and the public gateway has no matching route.
	c.Internal.GET("/download/*path", c.DownloadPresignedFile)
	c.Internal.HEAD("/download/*path", c.DownloadPresignedFileHead)
}

func (c *DownloadFile) DownloadFile(ctx *gin.Context) {
	pubkey := ctx.Param("pubkey")
	secret := ctx.Param("secret")
	fileHashWithExt := ctx.Param("fileHashWithExt")
	if fileHashWithExt == "" || pubkey == "" || secret == "" {
		response.Error(ctx, xerror.DownloadReqMissFileHash)
		return
	}
	fileHash := strings.TrimSuffix(fileHashWithExt, filepath.Ext(fileHashWithExt))
	generateLinkHash := encrypt.GenerateLinkHash(fileHash, pubkey, c.Config.Basic.SigningKey)
	// Constant-time comparison, so the signature cannot be guessed byte by byte from response times.
	if !hmac.Equal([]byte(generateLinkHash), []byte(secret)) {
		downloadguard.RecordMiss(ctx)
		response.Error(ctx, xerror.RequestParamsValidateError)
		return
	}

	apiCtx := apicontext.NewApiContext(ctx)
	obj, err := c.DownloadService.StatFile(apiCtx, fileHash)
	if err != nil {
		recordMissIf(ctx, err)
		response.Error(ctx, err)
		return
	}

	rangeHeader := ctx.GetHeader("Range")
	// secret is the signature of the download link (holding it allows downloading); it is not written to logs.
	log.Debugf("[DownloadFile] v1 download: fileHash=%s, pubkey=%s, contentType=%s, size=%d, range=%q",
		fileHash, logmask.Pubkey(pubkey), obj.ContentType, obj.Size, clip(rangeHeader))
	serveObject(ctx, obj, rangeHeader)
}

func (c *DownloadFile) DownloadFileHead(ctx *gin.Context) {
	pubkey := ctx.Param("pubkey")
	secret := ctx.Param("secret")
	fileHashWithExt := ctx.Param("fileHashWithExt")

	if fileHashWithExt == "" || pubkey == "" || secret == "" {
		response.Error(ctx, xerror.DownloadReqMissFileHash)
		return
	}

	fileHash := strings.TrimSuffix(fileHashWithExt, filepath.Ext(fileHashWithExt))

	generateLinkHash := encrypt.GenerateLinkHash(fileHash, pubkey, c.Config.Basic.SigningKey)
	// Constant-time comparison, so the signature cannot be guessed byte by byte from response times.
	if !hmac.Equal([]byte(generateLinkHash), []byte(secret)) {
		downloadguard.RecordMiss(ctx)
		response.Error(ctx, xerror.RequestParamsValidateError)
		return
	}

	// Metadata only: the body of the object is not read.
	apiCtx := apicontext.NewApiContext(ctx)
	obj, err := c.DownloadService.StatFile(apiCtx, fileHash)
	if err != nil {
		recordMissIf(ctx, err)
		response.Error(ctx, err)
		return
	}

	response.SendFileHead(ctx, obj.FileName, obj.ContentType, obj.Size)
}

func (c *DownloadFile) GetFileInfoByHash(ctx *gin.Context) {
	fileHash := ctx.Query("fileHash")
	if fileHash == "" {
		response.Error(ctx, xerror.DownloadReqMissFileHash)
		return
	}

	apiCtx := apicontext.NewApiContext(ctx)
	info, err := c.DownloadService.GetFileInfo(apiCtx, fileHash)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	response.Success(ctx, info, 0, "getFileInfoSuccess")
}

// DownloadPresignedFile downloads a file from the presigned-upload S3 bucket
// Route: GET /download/*path  (e.g. /download/files/abc123.pdf)
func (c *DownloadFile) DownloadPresignedFile(ctx *gin.Context) {
	s3Key := strings.TrimPrefix(ctx.Param("path"), "/")
	if s3Key == "" {
		response.Error(ctx, xerror.DownloadReqMissFileHash)
		return
	}

	obj, err := c.DownloadService.StatPresignedFile(ctx.Request.Context(), s3Key)
	if err != nil {
		recordMissIf(ctx, err)
		response.Error(ctx, err)
		return
	}

	rangeHeader := ctx.GetHeader("Range")
	// The content type of a v2 object is the value supplied by the uploader, so it is not logged.
	log.Debugf("[DownloadPresignedFile] v2 download: %s, size=%d, range=%q", obj.LogRef, obj.Size, clip(rangeHeader))
	serveObject(ctx, obj, rangeHeader)
}

// serveObject streams a stored object: the whole object (200) when there is no Range header or it is ignored, one byte
// range (206), or 416 with "Content-Range: bytes */size" when the range cannot be satisfied. Only the bytes that are
// sent are read from storage, and nothing is buffered.
func serveObject(ctx *gin.Context, obj *service.DownloadObject, rangeHeader string) {
	br := byteRange{start: 0, end: obj.Size - 1}
	partial := false

	if rangeHeader != "" {
		r, ignore, ok := parseByteRange(rangeHeader, obj.Size)
		switch {
		case ignore:
		case !ok:
			ctx.Header("Content-Range", fmt.Sprintf("bytes */%d", obj.Size))
			ctx.Status(http.StatusRequestedRangeNotSatisfiable)
			return
		default:
			br, partial = limitVideoChunk(r, obj.ContentType, rangeHeader), true
		}
	}

	if !partial && obj.Size <= 0 {
		// An empty object has no byte to send (answered like a failed download, as before)
		response.Error(ctx, xerror.DownloadFileFailure)
		return
	}

	body, err := obj.Open(ctx.Request.Context(), br.start, br.end)
	if err != nil {
		logOpenError(ctx, obj, br, err)
		response.Error(ctx, xerror.DownloadFileFailure)
		return
	}
	defer func() {
		if cerr := body.Close(); cerr != nil {
			log.Debugf("[serveObject] failed to close the object body: %s, err=%s", obj.LogRef, log.SafeErr(cerr))
		}
	}()
	response.SetObjectRef(ctx, obj.LogRef)

	if partial {
		response.StreamFileRange(ctx, body, obj.FileName, obj.ContentType, obj.Size, br.start, br.end)
		return
	}
	response.StreamEntireFile(ctx, body, obj.FileName, obj.ContentType, obj.Size)
}

// DownloadPresignedFileHead returns the file metadata
func (c *DownloadFile) DownloadPresignedFileHead(ctx *gin.Context) {
	s3Key := strings.TrimPrefix(ctx.Param("path"), "/")
	if s3Key == "" {
		response.Error(ctx, xerror.DownloadReqMissFileHash)
		return
	}

	// Metadata only: the body of the object is not read.
	obj, err := c.DownloadService.StatPresignedFile(ctx.Request.Context(), s3Key)
	if err != nil {
		recordMissIf(ctx, err)
		response.Error(ctx, err)
		return
	}

	response.SendFileHead(ctx, obj.FileName, obj.ContentType, obj.Size)
}

// openErrLog limits the ERROR lines of failed object reads to one per minute (the others at DEBUG).
var openErrLog = log.NewLimiter(time.Minute)

// logOpenError logs a failed read of an object once: a client that went away at DEBUG, an object that disappeared or
// changed since it was inspected (S3 404 / 400 / 412) at INFO, any other storage failure at ERROR.
func logOpenError(ctx *gin.Context, obj *service.DownloadObject, br byteRange, err error) {
	rid := apicontext.RequestID(ctx)
	var status interface{ HTTPStatusCode() int }
	switch {
	case errors.Is(err, context.Canceled):
		log.Debugf("[serveObject] client went away before the object was opened: %s, request_id=%s", obj.LogRef, rid)
	case service.IsClientSideS3Error(err) || errors.As(err, &status) && status.HTTPStatusCode() == http.StatusPreconditionFailed:
		log.Infof("[serveObject] object gone or changed since it was inspected: %s, request_id=%s, err=%s", obj.LogRef, rid, log.SafeErr(err))
	default:
		openErrLog.Errorf("[serveObject] failed to open the object: %s, request_id=%s, size=%d, start=%d, end=%d, err=%s",
			obj.LogRef, rid, obj.Size, br.start, br.end, log.SafeErr(err))
	}
}

// clip bounds a client-supplied header value written to a log line.
func clip(s string) string {
	const maxLen = 64
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}

// recordMissIf records a miss only when the file really does not exist (DB / remote / S3 failures do not count, so normal users are not banned during a backend outage).
func recordMissIf(ctx *gin.Context, err error) {
	if errors.Is(err, service.ErrPresignedObjectMissing) || errors.Is(err, service.ErrFileHashNotFound) {
		downloadguard.RecordMiss(ctx)
	}
}
