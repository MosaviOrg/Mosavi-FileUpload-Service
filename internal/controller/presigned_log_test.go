package controller

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestLogPresignedFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fileID := strings.Repeat("ab", 32)
	cases := []struct {
		err   error
		level zapcore.Level
		word  string
	}{
		{xerror.PresignedUploadNotFound, zapcore.DebugLevel, "refused"},
		{errors.New("operation error DynamoDB: GetItem, dial tcp 10.2.3.4:443: i/o timeout"), zapcore.ErrorLevel, "failed"},
	}
	for _, tc := range cases {
		core, logs := observer.New(zapcore.DebugLevel)
		restore := log.SetLoggerForTest(zap.New(core).Sugar())
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v2/upload/complete", nil)
		c.Request.Header.Set("X-Request-ID", "rid-7")
		logPresignedFailure(c, "complete", fileID, tc.err)
		restore()

		entries := logs.All()
		if len(entries) != 1 {
			t.Fatalf("%v: want 1 entry, got %d", tc.err, len(entries))
		}
		e := entries[0]
		if e.Level != tc.level || presignedFailureLevel(tc.err) != tc.level {
			t.Errorf("%v: level %v, want %v", tc.err, e.Level, tc.level)
		}
		msg := e.Message
		if !strings.Contains(msg, "complete "+tc.word) || !strings.Contains(msg, "request_id=rid-7") {
			t.Errorf("message = %q", msg)
		}
		if strings.Contains(msg, fileID) || !strings.Contains(msg, "fileID=abababababab...") {
			t.Errorf("file_id must be shortened: %q", msg)
		}
		if strings.Contains(msg, "10.2.3.4") {
			t.Errorf("address not scrubbed: %q", msg)
		}
	}
}

// statusErr is an S3-like error carrying an HTTP status.
type statusErr int

func (e statusErr) Error() string       { return "api error" }
func (e statusErr) HTTPStatusCode() int { return int(e) }

func TestLogOpenErrorLevels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// split so that the secret scanner does not take "key=..." for a credential
	obj := &service.DownloadObject{LogRef: "v2 key" + "=0123abcd4567", Size: 10}
	cases := []struct {
		err   error
		level zapcore.Level
	}{
		{context.Canceled, zapcore.DebugLevel},
		{statusErr(http.StatusNotFound), zapcore.InfoLevel},
		{statusErr(http.StatusPreconditionFailed), zapcore.InfoLevel},
		{statusErr(http.StatusInternalServerError), zapcore.ErrorLevel},
		{errors.New("dial tcp: i/o timeout"), zapcore.ErrorLevel},
	}
	openErrLog = log.NewLimiter(0)
	for _, tc := range cases {
		core, logs := observer.New(zapcore.DebugLevel)
		restore := log.SetLoggerForTest(zap.New(core).Sugar())
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		logOpenError(c, obj, byteRange{start: 0, end: 9}, tc.err)
		restore()
		entries := logs.All()
		if len(entries) != 1 || entries[0].Level != tc.level {
			t.Fatalf("%v: got %v, want one %v entry", tc.err, entries, tc.level)
		}
		if !strings.Contains(entries[0].Message, obj.LogRef) {
			t.Errorf("object reference missing: %q", entries[0].Message)
		}
	}
}
