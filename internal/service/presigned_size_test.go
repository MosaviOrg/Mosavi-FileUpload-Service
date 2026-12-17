package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
)

// Presigned part URLs do not bind the part length, so complete checks what was really stored against the size
// declared at init and MaxFileSize, and aborts an oversized upload.

func sizedRecord(declared int64, totalParts int) map[string]map[string]string {
	it := uploadingRecord(ownerLC, ago(time.Minute))
	it["file_size"] = map[string]string{"N": strconv.FormatInt(declared, 10)}
	it["total_parts"] = map[string]string{"N": strconv.Itoa(totalParts)}
	return it
}

func partsUploaded(n int) map[int]time.Time {
	parts := make(map[int]time.Time, n)
	for i := 1; i <= n; i++ {
		parts[i] = time.Now()
	}
	return parts
}

func TestComplete_OversizedUploadIsAbortedAndRefused(t *testing.T) {
	// Declared 6 MiB in 2 parts, but each part URL was used to store 5 GiB
	ddb := &condDynamo{item: sizedRecord(6<<20, 2)}
	s3f := &fakeS3{parts: partsUploaded(2), partSize: 5 << 30}
	svc := newBindingService(t, ddb, s3f)

	if _, err := svc.Complete(context.Background(), testFileID, uploaderPK); !errors.Is(err, xerror.PresignedFileTooLarge) {
		t.Fatalf("oversized upload must be refused with 4701, got %v", err)
	}
	if c := s3f.called(); c != "listparts:old-upload,abort:old-upload" {
		t.Fatalf("the upload must be aborted and not completed, S3 calls: %s", c)
	}
	if ddb.get("status") != "uploading" {
		t.Fatalf("record must not be marked completed")
	}
}

func TestComplete_StoredSizeWithinDeclaredCompletes(t *testing.T) {
	ddb := &condDynamo{item: sizedRecord(10<<20, 2)}
	s3f := &fakeS3{parts: partsUploaded(2), partSize: 5 << 20}
	svc := newBindingService(t, ddb, s3f)

	if c, err := svc.Complete(context.Background(), testFileID, uploaderPK); err != nil || c.Path == "" {
		t.Fatalf("upload of the declared size must complete: %+v %v", c, err)
	}
	if c := s3f.called(); strings.Contains(c, "abort") || !strings.Contains(c, "complete:old-upload") {
		t.Fatalf("unexpected S3 calls: %s", c)
	}
}

// MaxFileSize lowered after init: the stored size is checked against the current limit too
func TestComplete_MaxFileSizeLoweredSinceInit(t *testing.T) {
	ddb := &condDynamo{item: sizedRecord(200<<20, 2)}
	s3f := &fakeS3{parts: partsUploaded(2), partSize: 75 << 20}
	svc := newBindingService(t, ddb, s3f) // MaxFileSize 100 MiB

	if _, err := svc.Complete(context.Background(), testFileID, uploaderPK); !errors.Is(err, xerror.PresignedFileTooLarge) {
		t.Fatalf("150 MiB stored with MaxFileSize 100 MiB must be refused, got %v", err)
	}
}

// S3 lists at most 1000 parts per page: all pages are read, so an upload with more parts can complete and its whole
// size is checked.
func TestComplete_ListsAllPartPages(t *testing.T) {
	const n = 2500
	ddb := &condDynamo{item: sizedRecord(n*1024, n)}
	s3f := &fakeS3{parts: partsUploaded(n), partSize: 1024, pageSize: 1000}
	svc := newBindingService(t, ddb, s3f)

	if _, err := svc.Complete(context.Background(), testFileID, uploaderPK); err != nil {
		t.Fatalf("upload with %d parts must complete: %v", n, err)
	}
	if c := s3f.called(); strings.Count(c, "listparts:") != 3 {
		t.Fatalf("expected 3 ListParts pages, S3 calls: %s", c)
	}

	// The same upload with one byte more stored than declared is refused: every page counts
	ddb = &condDynamo{item: sizedRecord(n*1024-1, n)}
	s3f = &fakeS3{parts: partsUploaded(n), partSize: 1024, pageSize: 1000}
	svc = newBindingService(t, ddb, s3f)

	if _, err := svc.Complete(context.Background(), testFileID, uploaderPK); !errors.Is(err, xerror.PresignedFileTooLarge) {
		t.Fatalf("one byte over the declared size must be refused, got %v", err)
	}
}

// A part that ListParts returns without a size is not counted as empty: complete is refused (nothing is completed
// or aborted), while resuming the upload, which does not need the size, still works.
func TestComplete_PartWithoutSizeIsRefused(t *testing.T) {
	ddb := &condDynamo{item: sizedRecord(6<<20, 2)}
	s3f := &fakeS3{parts: partsUploaded(2), omitSize: true}
	svc := newBindingService(t, ddb, s3f)

	_, err := svc.Complete(context.Background(), testFileID, uploaderPK)
	if err == nil || !strings.Contains(err.Error(), "without a size") {
		t.Fatalf("complete must be refused when a part has no size, got %v", err)
	}
	if c := s3f.called(); c != "listparts:old-upload" {
		t.Fatalf("nothing may be completed or aborted, S3 calls: %s", c)
	}
	if ddb.get("status") != "uploading" {
		t.Fatalf("record must not be marked completed")
	}

	if _, n, err := initAs(svc, uploaderPK); err != nil || n != 0 {
		t.Fatalf("resume must still work: %d %v", n, err)
	}
}
