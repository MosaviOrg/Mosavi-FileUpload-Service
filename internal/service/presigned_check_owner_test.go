package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	uploaderPK = "02AbCdEf00112233445566778899aabbccddeeff00112233445566778899aabbcc"
	otherPK    = "03ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	testFileID = "9a8b7c6d5e4f00112233445566778899aabbccddeeff00112233445566778899"
)

// fakeDynamo implements only GetItem (returns item) and PutItem (records the written item).
type fakeDynamo struct {
	mu   sync.Mutex
	item map[string]any
	puts []map[string]any
}

func (f *fakeDynamo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch target := r.Header.Get("X-Amz-Target"); {
	case strings.HasSuffix(target, ".GetItem"):
		// Only the record with the requested file_id exists
		var in struct {
			Key map[string]map[string]string
		}
		_ = json.Unmarshal(body, &in)
		id, _ := f.item["file_id"].(map[string]string)
		if f.item == nil || in.Key["file_id"]["S"] != id["S"] {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Item": f.item})
	case strings.HasSuffix(target, ".PutItem"):
		var in struct {
			Item map[string]any
		}
		_ = json.Unmarshal(body, &in)
		f.puts = append(f.puts, in.Item)
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func completedItem(uploader string) map[string]any {
	it := map[string]any{
		"file_id": map[string]string{"S": testFileID},
		"s3_key":  map[string]string{"S": "files/" + testFileID + ".png"},
		"status":  map[string]string{"S": "completed"},
	}
	if uploader != "" {
		it["uploader_pubkey"] = map[string]string{"S": uploader}
	}
	return it
}

// newTestService builds the service on fake DynamoDB / S3 servers. crossUser sets CrossUserDedup, ownerOnly
// CheckOwnerOnly.
func newTestService(t *testing.T, ddb http.Handler, s3h http.Handler, crossUser, ownerOnly bool) *PresignedUploadService {
	t.Helper()
	dsrv := httptest.NewServer(ddb)
	t.Cleanup(dsrv.Close)
	creds := credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRETTEST", "")
	dc := dynamodb.New(dynamodb.Options{Region: "ap-northeast-1", BaseEndpoint: aws.String(dsrv.URL), Credentials: creds})

	if s3h == nil {
		s3h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotImplemented) })
	}
	ssrv := httptest.NewServer(s3h)
	t.Cleanup(ssrv.Close)
	sc := s3.New(s3.Options{Region: "ap-northeast-1", BaseEndpoint: aws.String(ssrv.URL), UsePathStyle: true, Credentials: creds})

	cfg := config.Env{PresignedUpload: config.PresignedUpload{
		Bucket: "bucket", DynamoDBTable: "table",
		MaxFileSize: 100 << 20, MinPartSize: 5 << 20, MaxTotalParts: 10000, PresignExpiry: 3600,
		CrossUserDedup: crossUser,
		CheckOwnerOnly: ownerOnly,
	}}
	return NewPresignedUploadService(
		&infra.PresignedS3Client{Client: sc, PresignClient: s3.NewPresignClient(sc), Bucket: "bucket"},
		repo.NewFileMetadataRepo(&infra.DynamoDBClient{Client: dc}, cfg),
		cfg,
	)
}

// The tests of CheckOwnerOnly run with CrossUserDedup (without it nobody gets another uploader's path).
func TestCheckOwnerOnlyOff_ReturnsPathToAnyone(t *testing.T) {
	svc := newTestService(t, &fakeDynamo{item: completedItem(uploaderPK)}, nil, true, false)
	r, err := svc.Check(context.Background(), testFileID, otherPK)
	if err != nil || !r.Exists || r.Path == "" || r.S3Key == "" {
		t.Fatalf("switch off must keep current behaviour: %+v %v", r, err)
	}
}

func TestCheckOwnerOnly(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t, &fakeDynamo{item: completedItem(strings.ToLower(uploaderPK))}, nil, true, true)

	// The uploader themselves (a different letter case also counts)
	r, err := svc.Check(ctx, testFileID, uploaderPK)
	if err != nil || !r.Exists || r.Path != "/api/v2/download/files/"+testFileID+".png" {
		t.Fatalf("uploader should get path: %+v %v", r, err)
	}
	// Others: they only learn that it exists, and get no path / key
	r, err = svc.Check(ctx, testFileID, otherPK)
	if err != nil || !r.Exists || r.Path != "" || r.S3Key != "" {
		t.Fatalf("other should not get path: %+v %v", r, err)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), testFileID) {
		t.Fatalf("response leaks key: %s", b)
	}
	// No Pubkey
	if r, _ = svc.Check(ctx, testFileID, ""); r.Path != "" {
		t.Fatalf("anonymous should not get path: %+v", r)
	}
	// The idempotent return of Complete must not give the path to others either
	if _, err := svc.Complete(ctx, testFileID, otherPK); !errors.Is(err, xerror.PresignedUploadNotFound) {
		t.Fatalf("other Complete on completed file should be refused, got %v", err)
	}
	if c, err := svc.Complete(ctx, testFileID, uploaderPK); err != nil || c.Path == "" {
		t.Fatalf("uploader Complete should be idempotent: %+v %v", c, err)
	}
}

// Old record (no uploader field): the path is still returned even with the switch on, so instant upload of old data is not broken.
func TestCheckOwnerOnly_LegacyRecord(t *testing.T) {
	svc := newTestService(t, &fakeDynamo{item: completedItem("")}, nil, true, true)
	r, err := svc.Check(context.Background(), testFileID, otherPK)
	if err != nil || r.Path == "" {
		t.Fatalf("legacy record should keep returning path: %+v %v", r, err)
	}
}

// Init writes the uploader pubkey (lower case) when creating a new record.
func TestInitRecordsUploader(t *testing.T) {
	ddb := &fakeDynamo{}
	s3h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`))
			return
		}
		w.WriteHeader(http.StatusNotImplemented)
	})
	svc := newTestService(t, ddb, s3h, false, false)
	res, err := svc.Init(context.Background(), testFileID, "a.png", 1024, "image/png", 0, uploaderPK)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if res.UploadID != "upload-1" {
		t.Fatalf("upload id: %+v", res)
	}
	if len(ddb.puts) != 1 {
		t.Fatalf("expected 1 PutItem, got %d", len(ddb.puts))
	}
	got, _ := json.Marshal(ddb.puts[0]["uploader_pubkey"])
	if !strings.Contains(string(got), strings.ToLower(uploaderPK)) {
		t.Fatalf("uploader_pubkey not recorded: %s", got)
	}
}

func TestIsClientSideS3Error(t *testing.T) {
	ctx := context.Background()
	status := 404
	s3h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>x</Message></Error>`))
	})
	srv := httptest.NewServer(s3h)
	defer srv.Close()
	sc := s3.New(s3.Options{Region: "ap-northeast-1", BaseEndpoint: aws.String(srv.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider("a", "b", ""), RetryMaxAttempts: 1})
	ds := &DownloadService{presignedS3Client: &infra.PresignedS3Client{Client: sc, Bucket: "bucket"}}

	for _, tc := range []struct {
		status int
		miss   bool
	}{{404, true}, {400, true}, {403, false}, {500, false}, {503, false}, {429, false}} {
		status = tc.status
		_, err := ds.StatPresignedFile(ctx, "files/x.png")
		if err == nil {
			t.Fatalf("status %d: expected error", tc.status)
		}
		if got := errors.Is(err, ErrPresignedObjectMissing); got != tc.miss {
			t.Errorf("status %d: miss=%v want %v (err=%v)", tc.status, got, tc.miss, err)
		}
		// The code / msg seen by clients are the same as before
		var xe *xerror.Error
		if !errors.As(err, &xe) || xe.Code != xerror.DownloadFileFailure.Code || xe.Msg != xerror.DownloadFileFailure.Msg {
			t.Errorf("status %d: response code changed: %v", tc.status, err)
		}
	}
}
