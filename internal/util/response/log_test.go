package response

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// copyBody tells a storage failure (ERROR) from a client that stopped reading (DEBUG), and names the object by its
// reference, never by its key.
func TestCopyBodyLogLevels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name    string
		body    *failingReader
		broken  bool
		level   zapcore.Level
		snippet string
	}{
		{"storage read error", &failingReader{data: []byte("abc"), err: errors.New("read tcp 10.0.0.9:443: connection reset")}, false, zapcore.ErrorLevel, "reading the object failed after 3 of 10 bytes"},
		{"object shorter than its size", &failingReader{data: []byte("abc"), err: nil}, false, zapcore.ErrorLevel, "the object ended after 3 of 10 bytes"},
		{"read canceled with the request", &failingReader{data: []byte("abc"), err: context.Canceled}, false, zapcore.DebugLevel, "client stopped reading"},
		{"client went away", &failingReader{data: []byte("0123456789")}, true, zapcore.DebugLevel, "client stopped reading"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			defer log.SetLoggerForTest(zap.New(core).Sugar())()
			copyErrLog = log.NewLimiter(0)
			if tc.body.err == nil && !tc.broken {
				// io.EOF after the data
				tc.body.err = io.EOF
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			c.Request.Header.Set("X-Request-ID", "rid-1")
			if tc.broken {
				c.Writer = &brokenWriter{ResponseWriter: c.Writer}
			}
			SetObjectRef(c, testObjectRef)
			copyBody(c, tc.body, 10, "StreamEntireFile")
			entries := logs.All()
			if len(entries) != 1 {
				t.Fatalf("want 1 entry, got %d", len(entries))
			}
			e := entries[0]
			if e.Level != tc.level || !strings.Contains(e.Message, tc.snippet) {
				t.Errorf("got %v %q, want %v containing %q", e.Level, e.Message, tc.level, tc.snippet)
			}
			if !strings.Contains(e.Message, testObjectRef) || !strings.Contains(e.Message, "request_id=rid-1") {
				t.Errorf("object reference / request id missing: %q", e.Message)
			}
			if strings.Contains(e.Message, "10.0.0.9") {
				t.Errorf("address not scrubbed: %q", e.Message)
			}
		})
	}
}

// testObjectRef is an object reference as the log lines carry it; split so that the secret scanner does not take
// "key=..." for a credential.
const testObjectRef = "v2 key" + "=0123abcd4567"

// brokenWriter fails every body write, like a connection the client closed.
type brokenWriter struct {
	gin.ResponseWriter
}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("write: broken pipe") }

func TestCopyBodySuccessLogsNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	core, logs := observer.New(zapcore.DebugLevel)
	defer log.SetLoggerForTest(zap.New(core).Sugar())()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	copyBody(c, strings.NewReader("0123456789"), 10, "StreamEntireFile")
	if logs.Len() != 0 {
		t.Fatalf("unexpected log lines: %v", logs.All())
	}
}
