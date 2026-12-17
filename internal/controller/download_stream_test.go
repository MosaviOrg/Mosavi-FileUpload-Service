package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/downloadguard"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/server/http/router"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/encrypt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/gin-gonic/gin"
)

// Downloads stream from S3: HEAD reads only the object metadata, and GET reads only the bytes it sends, so serving a
// large object does not hold it in memory.

func bigBody(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + i%26)
	}
	return b
}

func request(e *gin.Engine, method, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func TestPresignedDownloadReadsOnlyTheSentBytes(t *testing.T) {
	const size = 8 << 20
	body := bigBody(size)
	store := fakeObjectStore(body, "application/pdf")
	e := newPresignedDownloadEngine(t, store)

	// A small range: only those 10 bytes are read from S3, with If-Match on the ETag from HEAD
	w := request(e, http.MethodGet, "/api/v2/download/files/talk.mp3", "Range", "bytes=1000-1009")
	if w.Code != http.StatusPartialContent || w.Body.String() != string(body[1000:1010]) {
		t.Fatalf("range: status %d, body %q", w.Code, w.Body.String())
	}
	if store.bytesServed != 10 || store.ranges[0] != "bytes=1000-1009" || store.ifMatch[0] != store.etag {
		t.Fatalf("S3 served %d bytes for range %q (If-Match %q)", store.bytesServed, store.ranges, store.ifMatch)
	}

	// The whole object: streamed with its Content-Length
	w = request(e, http.MethodGet, "/api/v2/download/files/talk.mp3")
	if w.Code != http.StatusOK || w.Body.Len() != size || w.Header().Get("Content-Length") != strconv.Itoa(size) {
		t.Fatalf("whole: status %d, %d bytes, Content-Length %q", w.Code, w.Body.Len(), w.Header().Get("Content-Length"))
	}
	if got := store.ranges[1]; got != fmt.Sprintf("bytes=0-%d", size-1) {
		t.Fatalf("whole object read as %q", got)
	}
}

func TestPresignedDownloadHeadReadsNoBody(t *testing.T) {
	const size = 8 << 20
	store := fakeObjectStore(bigBody(size), "video/mp4")
	e := newPresignedDownloadEngine(t, store)

	w := request(e, http.MethodHead, "/api/v2/download/files/talk.mp3")
	if w.Code != http.StatusOK || w.Header().Get("Content-Length") != strconv.Itoa(size) || w.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("HEAD: status %d, Content-Length %q, Content-Type %q", w.Code, w.Header().Get("Content-Length"), w.Header().Get("Content-Type"))
	}
	if store.gets != 0 || store.bytesServed != 0 || store.heads != 1 {
		t.Fatalf("HEAD read the object: gets=%d bytes=%d heads=%d", store.gets, store.bytesServed, store.heads)
	}

	// A missing object is still a miss with the same JSON error
	w = request(e, http.MethodHead, "/api/v2/download/files/none.mp3")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), strconv.Itoa(xerror.DownloadFileFailure.Code)) {
		t.Fatalf("missing object: status %d body %q", w.Code, w.Body.String())
	}
}

// When the object changes between HEAD and GET, S3 refuses the read (If-Match) and the client gets the download error
// instead of bytes of another object.
func TestPresignedDownloadObjectChangedAfterHead(t *testing.T) {
	store := fakeObjectStore(bigBody(100), "audio/mpeg")
	orig := store.etag
	// The object is replaced right after HEAD: the GET sees another ETag
	e := newPresignedDownloadEngine(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			store.mu.Lock()
			store.etag = `"etag-2"`
			store.mu.Unlock()
		}
		store.ServeHTTP(w, r)
	}))

	w := request(e, http.MethodGet, "/api/v2/download/files/talk.mp3", "Range", "bytes=0-9")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), strconv.Itoa(xerror.DownloadFileFailure.Code)) {
		t.Fatalf("changed object: status %d body %q", w.Code, w.Body.String())
	}
	if store.ifMatch[0] != orig || store.bytesServed != 0 {
		t.Fatalf("If-Match %q, bytes %d", store.ifMatch, store.bytesServed)
	}
}

// Legacy v1 downloads (file info in PostgreSQL, object in the legacy bucket) stream the same way. Needs PostgreSQL:
// skipped when FILEUPLOAD_TEST_PG_DSN (a postgres:// URL of a throwaway database) is not set.
func TestV1DownloadStreamsPG(t *testing.T) {
	dsn := os.Getenv("FILEUPLOAD_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("FILEUPLOAD_TEST_PG_DSN not set")
	}

	client, err := ent.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	if err := client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}

	const (
		fileHash = "5d2e8c1f0b7a4936e8d1c2b3a4f5e6d7"
		pubkey   = "7f3c2b1a0e9d8c7b6a5f4e3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b"
	)
	signingKey := strings.Repeat("test-only-", 4) // a placeholder link-signing secret for this test
	_, _ = client.MossAwsFileInfo.Delete().Exec(ctx)
	client.MossAwsFileInfo.Create().SetID(1).SetFileHash(fileHash).SetFileHashBeforeConvert(fileHash).
		SetFileKey("legacy/talk.mp3").SetBucketName("legacy-bucket").SetExt(".mp3").SetSize(4 << 20).SaveX(ctx)
	t.Cleanup(func() { _, _ = client.MossAwsFileInfo.Delete().Exec(ctx) })

	const size = 4 << 20
	body := bigBody(size)
	store := &objectStore{objects: map[string][]byte{"/legacy-bucket/legacy/talk.mp3": body}, contentType: "binary/octet-stream", etag: `"v1"`}
	srv := httptest.NewServer(store)
	t.Cleanup(srv.Close)

	creds := credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRETTEST", "")
	sc := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(srv.URL), UsePathStyle: true, Credentials: creds})
	cfg := config.Env{Basic: config.Basic{SigningKey: signingKey}}

	gin.SetMode(gin.TestMode)
	e := gin.New()
	groups := router.CreateGroups(e)
	RegisterDownloadFile(DownloadFile{
		Config:   cfg,
		Route:    groups.FileV1,
		RouteV2:  groups.FileV2,
		Internal: groups.Internal,
		DownloadService: service.NewDownloadService(service.NewAwsS3Service(&infra.AwsS3Client{S3Client: sc}), nil,
			repo.NewDownloadFileRepo(&infra.MossDBClient{Client: client}, cfg), cfg),
		Guard: downloadguard.New(downloadguard.SettingsFrom(config.DownloadGuard{}), downloadguard.NewMemoryStore()),
	})

	path := "/api/v1/download/" + pubkey + "/" + encrypt.GenerateLinkHash(fileHash, pubkey, signingKey) + "/" + fileHash + ".mp3"

	w := request(e, http.MethodHead, path)
	if w.Code != http.StatusOK || w.Header().Get("Content-Length") != strconv.Itoa(size) || store.gets != 0 {
		t.Fatalf("HEAD: status %d, Content-Length %q, gets %d", w.Code, w.Header().Get("Content-Length"), store.gets)
	}

	w = request(e, http.MethodGet, path, "Range", "bytes=10-19")
	if w.Code != http.StatusPartialContent || w.Body.String() != string(body[10:20]) || store.bytesServed != 10 {
		t.Fatalf("range: status %d, body %q, served %d", w.Code, w.Body.String(), store.bytesServed)
	}
	// The Content-Type comes from the stored extension, as before
	if got := w.Header().Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type %q", got)
	}

	w = request(e, http.MethodGet, path)
	if w.Code != http.StatusOK || w.Body.Len() != size {
		t.Fatalf("whole: status %d, %d bytes", w.Code, w.Body.Len())
	}
}
