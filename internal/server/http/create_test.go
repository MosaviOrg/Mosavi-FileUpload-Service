package http

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/gin-gonic/gin"
)

// The built-in gin.Logger() of gin.Default() writes the full path (including the download link signature) to gin.DefaultWriter; confirm it is not enabled.
func TestCreateDoesNotUseGinDefaultLogger(t *testing.T) {
	var buf bytes.Buffer
	origOut, origErr := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = &buf, &buf
	t.Cleanup(func() { gin.DefaultWriter, gin.DefaultErrorWriter = origOut, origErr })

	engine := Create(config.Env{Basic: config.Basic{Env: gin.TestMode}})
	const secret = "deadbeefcafebabe0123456789abcdef"
	engine.GET("/api/v1/download/:pubkey/:secret/:fileHashWithExt", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/api/v1/download/npub123/"+secret+"/hash.jpg", nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if bytes.Contains(buf.Bytes(), []byte(secret)) {
		t.Fatalf("gin default writer contains secret: %s", buf.String())
	}
}
