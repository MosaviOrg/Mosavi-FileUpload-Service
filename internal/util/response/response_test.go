package response

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func assertDownloadSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("Content-Security-Policy"); got != "sandbox" {
		t.Errorf("Content-Security-Policy = %q, want sandbox", got)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := h.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", got)
	}
}

func TestStreamEntireFile_ActiveContentIsSandboxed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := "<script>alert(1)</script>"
	for _, ct := range []string{"text/html", "image/svg+xml", "application/javascript", "image/png"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		StreamEntireFile(c, strings.NewReader(body), "x.html", ct, int64(len(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", ct, w.Code)
		}
		assertDownloadSecurityHeaders(t, w.Header())
		// Content-Type keeps the value from upload time (clients handle files by type, so it is not changed)
		if got := w.Header().Get("Content-Type"); got != ct {
			t.Errorf("Content-Type = %q, want %q", got, ct)
		}
		if w.Body.String() != body || w.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
			t.Errorf("body %q, Content-Length %q", w.Body.String(), w.Header().Get("Content-Length"))
		}
	}
}

// An empty object is answered like a failed download (JSON error), as before.
func TestStreamEntireFile_EmptyIsAnError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	StreamEntireFile(c, strings.NewReader(""), "a.png", "image/png", 0)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"code"`) {
		t.Fatalf("status %d body %q", w.Code, w.Body.String())
	}
}

func TestStreamFileRange_IsSandboxed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	data := "<html><script>alert(1)</script></html>"
	StreamFileRange(c, strings.NewReader(data[:5]), "x.html", "text/html", int64(len(data)), 0, 4)
	if w.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", w.Code)
	}
	assertDownloadSecurityHeaders(t, w.Header())
}

// A range outside the file is answered 416; a single-byte range is 206. body holds exactly the requested bytes.
func TestStreamFileRange_RangeBounds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	data := "0123456789"

	for _, tc := range []struct {
		start, end int64
		status     int
	}{
		{0, 0, http.StatusPartialContent},
		{3, 9, http.StatusPartialContent},
		{0, 10, http.StatusRequestedRangeNotSatisfiable},
		{5, 3, http.StatusRequestedRangeNotSatisfiable},
		{-1, 3, http.StatusRequestedRangeNotSatisfiable},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)

		var body string
		if tc.status == http.StatusPartialContent {
			body = data[tc.start : tc.end+1]
		}
		StreamFileRange(c, strings.NewReader(body), "a.mp3", "audio/mpeg", int64(len(data)), tc.start, tc.end)

		if w.Code != tc.status {
			t.Errorf("range %d-%d: status = %d, want %d", tc.start, tc.end, w.Code, tc.status)
		}

		if tc.status == http.StatusPartialContent {
			if w.Body.String() != body || w.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
				t.Errorf("range %d-%d: body %q, Content-Length %q", tc.start, tc.end, w.Body.String(), w.Header().Get("Content-Length"))
			}
			if got, want := w.Header().Get("Content-Range"), "bytes "+strconv.FormatInt(tc.start, 10)+"-"+strconv.FormatInt(tc.end, 10)+"/10"; got != want {
				t.Errorf("Content-Range %q, want %q", got, want)
			}
		}
	}
}

// A HEAD answer carries the size and the download headers, and no body.
func TestSendFileHead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	SendFileHead(c, "a.mp4", "video/mp4", 1<<40)
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("status %d, body length %d", w.Code, w.Body.Len())
	}
	if got := w.Header().Get("Content-Length"); got != strconv.FormatInt(1<<40, 10) {
		t.Fatalf("Content-Length %q", got)
	}
	assertDownloadSecurityHeaders(t, w.Header())
}
