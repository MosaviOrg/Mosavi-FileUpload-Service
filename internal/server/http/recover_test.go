package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// A panicking handler answers 500, the server keeps serving, and the panic is one ERROR line with the stack, the
// route template and the request id (no request headers, no real path).
func TestPanicRecoveredAndLogged(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	defer log.SetLoggerForTest(zap.New(core).Sugar())()

	engine := Create(config.Env{Basic: config.Basic{Env: gin.TestMode}})
	engine.GET("/api/v2/download/*path", func(c *gin.Context) { panic("handler bug") })

	req := httptest.NewRequest(http.MethodGet, "/api/v2/download/files/secret-key.pdf", nil)
	req.Header.Set("X-Request-ID", "rid-9")
	req.Header.Set("Authorization", "Bearer should-not-be-logged")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}

	var panics []observer.LoggedEntry
	for _, e := range logs.All() {
		if e.Message == "panic recovered in HTTP handler" {
			panics = append(panics, e)
		}
	}
	if len(panics) != 1 || panics[0].Level != zapcore.ErrorLevel {
		t.Fatalf("want one ERROR panic entry, got %v", logs.All())
	}
	m := panics[0].ContextMap()
	if m["panic"] != "handler bug" || m["route"] != "/api/v2/download/*path" || m["request_id"] != "rid-9" {
		t.Errorf("fields = %v", m)
	}
	if st, _ := m["stacktrace"].(string); !strings.Contains(st, "TestPanicRecoveredAndLogged") {
		t.Errorf("stack missing: %q", st)
	}
	for _, e := range logs.All() {
		for k, v := range e.ContextMap() {
			s, _ := v.(string)
			if strings.Contains(s, "secret-key") || strings.Contains(s, "should-not-be-logged") {
				t.Errorf("entry %q field %q leaks: %s", e.Message, k, s)
			}
		}
	}

	// The engine still serves after the panic.
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("health after panic = %d", w.Code)
	}
}
