package apicontext

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRequestID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := map[string]string{
		"0f8b1c2e-1234-4abc-9def-001122334455": "0f8b1c2e-1234-4abc-9def-001122334455",
		"bad id\twith\"quotes":                 "bad?id?with?quotes",
		strings.Repeat("a", 100):               strings.Repeat("a", 64),
		"":                                     "",
	}
	for in, want := range cases {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		c.Request.Header.Set("X-Request-ID", in)
		if got := RequestID(c); got != want {
			t.Errorf("RequestID(%q) = %q, want %q", in, got, want)
		}
	}
}
