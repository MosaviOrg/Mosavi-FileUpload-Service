package response

import "C"
import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
)

// Success  response
func Success[T any](c *gin.Context, data T, code int, msg string) {
	r := res.Result[T]{}

	r.Data = data
	r.Msg = msg
	r.Code = code
	c.JSON(http.StatusOK, r)
}

// setFileHeaders sets the headers shared by every download response of a stored file.
func setFileHeaders(c *gin.Context, fileName, contentType string) {
	SetDownloadSecurityHeaders(c)
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", fmt.Sprintf("%s%s", "attachment; filename=", fileName))
	c.Header("Accept-Ranges", "bytes")
	c.Header("Access-Control-Allow-Headers", "*")
	c.Header("Access-Control-Allow-Methods", "GET, HEAD")
	c.Header("Access-Control-Allow-Origin", "*")
}

// SendFileHead answers a HEAD request for a stored file of fileSize bytes (200, no body).
func SendFileHead(c *gin.Context, fileName, contentType string, fileSize int64) {
	setFileHeaders(c, fileName, contentType)
	c.Header("Content-Length", strconv.FormatInt(fileSize, 10))
	c.Status(http.StatusOK)
}

// StreamEntireFile sends a whole stored file (200) by copying body, which must hold exactly fileSize bytes. Nothing is
// buffered: memory use does not depend on the file size.
func StreamEntireFile(c *gin.Context, body io.Reader, fileName, contentType string, fileSize int64) {
	if fileSize <= 0 {
		Error(c, xerror.DownloadFileFailure)
		return
	}

	setFileHeaders(c, fileName, contentType)
	c.Header("Content-Length", strconv.FormatInt(fileSize, 10))
	c.Status(http.StatusOK)

	// The status line is already sent; on a failure the client sees a body shorter than Content-Length.
	copyBody(c, body, fileSize, "StreamEntireFile")
}

// StreamFileRange sends the bytes start..end (both inclusive) of a stored file of fileSize bytes as 206 Partial Content
// by copying body, which must hold exactly those bytes. It is only called for a Range request, so the answer is always
// 206 (also for a single-byte range such as "bytes=0-0", which iOS players use as a probe). A range outside the file
// is answered 416.
func StreamFileRange(c *gin.Context, body io.Reader, fileName, contentType string, fileSize, start, end int64) {
	if start < 0 || start > end || end >= fileSize {
		log.Debugf("[StreamFileRange] range not satisfiable: %s, fileSize=%d, start=%d, end=%d", objectRef(c), fileSize, start, end)
		c.Header("Content-Range", fmt.Sprintf("bytes */%d", fileSize))
		c.AbortWithStatus(http.StatusRequestedRangeNotSatisfiable)
		return
	}

	setFileHeaders(c, fileName, contentType)

	length := end - start + 1
	c.Header("Content-Length", strconv.FormatInt(length, 10))
	c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, fileSize))
	c.Status(http.StatusPartialContent) // 206 Partial Content

	// Response headers are not logged: Content-Disposition contains the file name (a value derived from the s3Key under v2). Only lengths / ranges, which do not identify anything, are recorded.
	log.Debugf("[StreamFileRange] partial response: %s, fileSize=%d, start=%d, end=%d", objectRef(c), fileSize, start, end)

	copyBody(c, body, length, "StreamFileRange")
}

// objectRefKey is the gin context key of the object reference written to the log lines of a download.
const objectRefKey = "response.objectRef"

// SetObjectRef records how the log lines of this download name the object (service.DownloadObject.LogRef: a v1 file
// hash or a tag of the v2 key, never the key itself).
func SetObjectRef(c *gin.Context, ref string) {
	c.Set(objectRefKey, ref)
}

func objectRef(c *gin.Context) string {
	if v, ok := c.Get(objectRefKey); ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "object=unknown"
}

// copyErrLog limits the ERROR lines of storage read failures to one per minute (the others at DEBUG).
var copyErrLog = log.NewLimiter(time.Minute)

// copyBody sends want bytes of body to the client and logs a failure once: a storage read error or a body shorter than
// want at ERROR (with the object reference and the request id), a client that stopped reading (closed the connection,
// seeked in a player) at DEBUG.
func copyBody(c *gin.Context, body io.Reader, want int64, op string) {
	src := &readErrRecorder{r: body}
	n, err := io.CopyN(c.Writer, src, want)
	if err == nil {
		return
	}
	rid := apicontext.RequestID(c)
	switch {
	case src.err != nil && !errors.Is(src.err, context.Canceled):
		copyErrLog.Errorf("[%s] reading the object failed after %d of %d bytes: %s, request_id=%s, err=%s",
			op, n, want, objectRef(c), rid, log.SafeErr(src.err))
	case src.err == nil && errors.Is(err, io.EOF):
		copyErrLog.Errorf("[%s] the object ended after %d of %d bytes: %s, request_id=%s", op, n, want, objectRef(c), rid)
	default:
		log.Debugf("[%s] client stopped reading after %d of %d bytes: %s, request_id=%s, err=%s",
			op, n, want, objectRef(c), rid, log.SafeErr(err))
	}
}

// readErrRecorder remembers the first read error other than io.EOF, so that copyBody can tell a storage failure from
// a client that went away (a write error).
type readErrRecorder struct {
	r   io.Reader
	err error
}

func (r *readErrRecorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF && r.err == nil {
		r.err = err
	}
	return n, err
}

// SetDownloadSecurityHeaders adds security headers when serving user-uploaded files.
// The Content-Type of a file comes from the extension at upload time (text/html, image/svg+xml, application/javascript, etc. are returned as they are),
// and when opened directly in a browser no script may run under the domain of this service / the gateway:
//   - Content-Security-Policy: sandbox  treats the document as an opaque origin and forbids scripts / forms / popups
//   - X-Content-Type-Options: nosniff  forbids sniffing non-HTML types as HTML / script
//
// Not affected when used as an <img> / <video> subresource or downloaded by a native client (CSP only applies to a document created from that response).
// The gateway sets the same values on the same route, and they take effect as well when this service is accessed directly.
func SetDownloadSecurityHeaders(c *gin.Context) {
	c.Header("Content-Security-Policy", "sandbox")
	c.Header("X-Content-Type-Options", "nosniff")
}

// Error response
func Error(c *gin.Context, err error) {
	r := res.Result[any]{}
	var (
		e *xerror.Error
	)
	if errors.As(err, &e) {
		r.Msg = e.Msg
		r.Code = e.Code
	} else {
		r.Msg = xerror.InternalServerError.Msg
		r.Code = xerror.InternalServerError.Code
	}
	r.Data = nil
	c.JSON(http.StatusOK, r)
}
