package middlewares

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-contrib/requestid"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func newObservedEngine(t *testing.T) (*gin.Engine, *observer.ObservedLogs) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	core, logs := observer.New(zapcore.DebugLevel)
	t.Cleanup(log.SetLoggerForTest(zap.New(core).Sugar()))

	engine := gin.New()
	engine.Use(requestid.New())
	engine.Use(Logger())
	v1 := engine.Group("/api/v1")
	v1.GET("/download/:pubkey/:secret/:fileHashWithExt", func(c *gin.Context) { c.Status(http.StatusOK) })
	v2 := engine.Group("/api/v2")
	v2.GET("/download/*path", func(c *gin.Context) { c.Status(http.StatusOK) })
	engine.GET("/fail", func(c *gin.Context) { c.Status(http.StatusInternalServerError) })
	return engine, logs
}

// The access line is DEBUG for ordinary answers and INFO for a 5xx, and carries the request id.
func TestLoggerLevelAndRequestID(t *testing.T) {
	engine, logs := newObservedEngine(t)
	for _, tc := range []struct {
		path  string
		level zapcore.Level
	}{
		{"/api/v2/download/files/x.pdf", zapcore.DebugLevel},
		{"/fail", zapcore.InfoLevel},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("X-Request-ID", "req-123")
		engine.ServeHTTP(httptest.NewRecorder(), req)
		entries := logs.TakeAll()
		if len(entries) != 1 {
			t.Fatalf("%s: want 1 log entry, got %d", tc.path, len(entries))
		}
		if entries[0].Level != tc.level {
			t.Errorf("%s: level = %v, want %v", tc.path, entries[0].Level, tc.level)
		}
		if got := entries[0].ContextMap()["request_id"]; got != "req-123" {
			t.Errorf("%s: request_id = %v", tc.path, got)
		}
	}
}

func TestLoggerDoesNotWriteDownloadSecret(t *testing.T) {
	const secret = "deadbeefcafebabe0123456789abcdef"
	const s3Key = "files/very-private-key-abc123.pdf"
	cases := []struct {
		name      string
		url       string
		wantRoute string
		secrets   []string
		wantKeys  []string
	}{
		{"v1 signed link", "/api/v1/download/npub123/" + secret + "/hash.jpg?fileHash=" + secret, "/api/v1/download/:pubkey/:secret/:fileHashWithExt", []string{secret, "npub123"}, []string{"fileHash"}},
		{"v2 s3 key", "/api/v2/download/" + s3Key, "/api/v2/download/*path", []string{s3Key, "very-private-key"}, []string{}},
		{"unmatched", "/api/v1/download/npub123/" + secret, "unmatched", []string{secret}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, logs := newObservedEngine(t)
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			entries := logs.All()
			if len(entries) != 1 {
				t.Fatalf("want 1 log entry, got %d", len(entries))
			}
			fields := entries[0].ContextMap()
			if got := fields["route"]; got != tc.wantRoute {
				t.Errorf("route = %v, want %v", got, tc.wantRoute)
			}
			if got := fields["method"]; got != http.MethodGet {
				t.Errorf("method = %v", got)
			}
			if got := fields["status"]; got != int64(w.Code) {
				t.Errorf("status = %v, want %d", got, w.Code)
			}
			if _, ok := fields["elapsed"]; !ok {
				t.Error("elapsed missing")
			}
			if _, ok := fields["path"]; ok {
				t.Error("raw path must not be logged")
			}
			if _, ok := fields["query"]; ok {
				t.Error("raw query must not be logged")
			}
			keys, _ := fields["query_keys"].([]interface{})
			if len(keys) != len(tc.wantKeys) {
				t.Errorf("query_keys = %v, want %v", keys, tc.wantKeys)
			}
			for i, k := range tc.wantKeys {
				if i < len(keys) && keys[i] != k {
					t.Errorf("query_keys[%d] = %v, want %v", i, keys[i], k)
				}
			}
			// Neither the secret nor the s3Key may appear in the string form of any field.
			for k, v := range fields {
				s := toString(v)
				for _, sec := range tc.secrets {
					if strings.Contains(s, sec) {
						t.Errorf("field %q contains secret %q: %s", k, sec, s)
					}
				}
			}
		})
	}
}

func toString(v interface{}) string {
	switch x := v.(type) {
	case string:
		return x
	case []interface{}:
		parts := make([]string, 0, len(x))
		for _, p := range x {
			parts = append(parts, toString(p))
		}
		return strings.Join(parts, ",")
	default:
		return ""
	}
}
