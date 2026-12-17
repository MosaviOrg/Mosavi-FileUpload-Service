package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/downloadguard"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/server/http/router"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/gin-gonic/gin"
)

func TestParseByteRange(t *testing.T) {
	const size = 10

	cases := []struct {
		header      string
		ignore, ok  bool
		start, end  int64
		explicitEnd bool
	}{
		{header: "bytes=0-1", ok: true, start: 0, end: 1, explicitEnd: true},
		{header: "bytes=0-0", ok: true, start: 0, end: 0, explicitEnd: true},
		{header: "bytes=0-", ok: true, start: 0, end: 9},
		{header: "bytes=4-", ok: true, start: 4, end: 9},
		{header: "bytes=5-100", ok: true, start: 5, end: 9, explicitEnd: true}, // end clamped to the object
		{header: "bytes=-3", ok: true, start: 7, end: 9, explicitEnd: true},
		{header: "bytes=-30", ok: true, start: 0, end: 9, explicitEnd: true},
		{header: " bytes=2-3 ", ok: true, start: 2, end: 3, explicitEnd: true},
		{header: "bytes=10-", ok: false}, // start at the end of the object
		{header: "bytes=10-20", ok: false},
		{header: "bytes=5-3", ok: false}, // end before start
		{header: "bytes=-0", ok: false},
		{header: "bytes=a-b", ok: false},
		{header: "bytes=5", ok: false},
		{header: "items=0-1", ignore: true}, // other unit: ignored, whole object
		{header: "bytes=0-1,4-5", ignore: true},
	}

	for _, tc := range cases {
		r, ignore, ok := parseByteRange(tc.header, size)
		if ignore != tc.ignore || ok != tc.ok {
			t.Errorf("%q: ignore=%v ok=%v, want ignore=%v ok=%v", tc.header, ignore, ok, tc.ignore, tc.ok)
			continue
		}

		if ok && (r.start != tc.start || r.end != tc.end || r.explicitEnd != tc.explicitEnd) {
			t.Errorf("%q: got %+v, want start=%d end=%d explicitEnd=%v", tc.header, r, tc.start, tc.end, tc.explicitEnd)
		}
	}

	if _, _, ok := parseByteRange("bytes=0-", 0); ok {
		t.Error("an empty object has no satisfiable range")
	}
}

func TestLimitVideoChunk(t *testing.T) {
	const size = 5 << 20

	r, _, _ := parseByteRange("bytes=100-", size)
	if got := limitVideoChunk(r, "video/mp4", "bytes=100-"); got.end != 100+maxVideoChunk-1 {
		t.Fatalf("open-ended mp4 range must be limited to 1 MiB, got end=%d", got.end)
	}

	r, _, _ = parseByteRange("bytes=0-", size)
	if got := limitVideoChunk(r, "video/mp4", "bytes=0-"); got.end != size-1 {
		t.Fatalf("bytes=0- on mp4 returns the whole object, got end=%d", got.end)
	}

	r, _, _ = parseByteRange("bytes=100-", size)
	if got := limitVideoChunk(r, "audio/mpeg", "bytes=100-"); got.end != size-1 {
		t.Fatalf("audio is not limited, got end=%d", got.end)
	}
}

// objectStore is a fake S3 bucket for downloads: HeadObject, and GetObject with or without a single Range and If-Match.
// It records what was asked and how many body bytes it sent.
type objectStore struct {
	mu          sync.Mutex
	objects     map[string][]byte // path suffix -> body
	contentType string
	etag        string
	gets        int
	heads       int
	ranges      []string
	ifMatch     []string
	bytesServed int64
}

func (o *objectStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()

	var body []byte
	found := false
	for suffix, b := range o.objects {
		if strings.HasSuffix(r.URL.Path, suffix) {
			body, found = b, true
		}
	}
	if !found {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", o.contentType)
	w.Header().Set("ETag", o.etag)
	w.Header().Set("Accept-Ranges", "bytes")

	switch r.Method {
	case http.MethodHead:
		o.heads++
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		o.gets++
		o.ranges = append(o.ranges, r.Header.Get("Range"))
		o.ifMatch = append(o.ifMatch, r.Header.Get("If-Match"))
		if m := r.Header.Get("If-Match"); m != "" && m != o.etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		status, part := http.StatusOK, body
		if rg := r.Header.Get("Range"); rg != "" {
			var a, b int
			if _, err := fmt.Sscanf(rg, "bytes=%d-%d", &a, &b); err != nil || a > b || b >= len(body) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			status, part = http.StatusPartialContent, body[a:b+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(body)))
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(status)
		n, _ := w.Write(part)
		o.bytesServed += int64(n)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// fakeObjectStore serves one object at files/talk.mp3, with the Content-Type stored at upload time.
func fakeObjectStore(body []byte, contentType string) *objectStore {
	return &objectStore{objects: map[string][]byte{"/files/talk.mp3": body}, contentType: contentType, etag: `"etag-1"`}
}

func newPresignedDownloadEngine(t *testing.T, store http.Handler) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	srv := httptest.NewServer(store)
	t.Cleanup(srv.Close)

	creds := credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRETTEST", "")
	sc := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(srv.URL), UsePathStyle: true, Credentials: creds})
	cfg := config.Env{}

	e := gin.New()
	groups := router.CreateGroups(e)
	RegisterDownloadFile(DownloadFile{
		Config:          cfg,
		Route:           groups.FileV1,
		RouteV2:         groups.FileV2,
		Internal:        groups.Internal,
		DownloadService: service.NewDownloadService(nil, &infra.PresignedS3Client{Client: sc, Bucket: "bucket"}, nil, cfg),
		Guard:           downloadguard.New(downloadguard.SettingsFrom(config.DownloadGuard{}), downloadguard.NewMemoryStore()),
	})

	return e
}

// Streaming an audio object: the stored media type is returned and single ranges (the probes and reads AVPlayer
// sends) get 206; ranges outside the object get 416 instead of a server error.
func TestPresignedDownloadAudioRanges(t *testing.T) {
	body := []byte("0123456789")
	e := newPresignedDownloadEngine(t, fakeObjectStore(body, "audio/mpeg"))

	cases := []struct {
		rangeHeader  string
		status       int
		contentRange string
		body         string
	}{
		{"", http.StatusOK, "", "0123456789"},
		{"bytes=0-1", http.StatusPartialContent, "bytes 0-1/10", "01"},
		{"bytes=0-0", http.StatusPartialContent, "bytes 0-0/10", "0"},
		{"bytes=0-", http.StatusPartialContent, "bytes 0-9/10", "0123456789"},
		{"bytes=5-100", http.StatusPartialContent, "bytes 5-9/10", "56789"},
		{"bytes=-4", http.StatusPartialContent, "bytes 6-9/10", "6789"},
		{"bytes=9-3", http.StatusRequestedRangeNotSatisfiable, "bytes */10", ""},
		{"bytes=10-", http.StatusRequestedRangeNotSatisfiable, "bytes */10", ""},
		{"items=0-1", http.StatusOK, "", "0123456789"},
	}

	for _, tc := range cases {
		var hdr []string
		if tc.rangeHeader != "" {
			hdr = []string{"Range", tc.rangeHeader}
		}

		w := get(e, "/api/v2/download/files/talk.mp3", "", hdr...)

		if w.Code != tc.status {
			t.Errorf("%q: status %d, want %d", tc.rangeHeader, w.Code, tc.status)
			continue
		}

		if got := w.Header().Get("Content-Range"); got != tc.contentRange {
			t.Errorf("%q: Content-Range %q, want %q", tc.rangeHeader, got, tc.contentRange)
		}

		if tc.status == http.StatusRequestedRangeNotSatisfiable {
			continue
		}

		if got := w.Header().Get("Content-Type"); got != "audio/mpeg" {
			t.Errorf("%q: Content-Type %q, want audio/mpeg", tc.rangeHeader, got)
		}

		if got := w.Header().Get("Accept-Ranges"); !strings.EqualFold(got, "bytes") {
			t.Errorf("%q: Accept-Ranges %q", tc.rangeHeader, got)
		}

		if w.Body.String() != tc.body {
			t.Errorf("%q: body %q, want %q", tc.rangeHeader, w.Body.String(), tc.body)
		}

		if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(tc.body)) {
			t.Errorf("%q: Content-Length %q, want %d", tc.rangeHeader, got, len(tc.body))
		}
	}
}
