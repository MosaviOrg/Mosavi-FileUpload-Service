package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
)

// Deduplication modes. By default an uploader never receives or reuses another uploader's upload: every uploader
// has its own registration and object. With CrossUserDedup the completed shared registration is handed to everyone,
// and with CheckOwnerOnly as well nobody is locked out of sending a file because someone else completed it.

func completedRecord(uploader string) map[string]map[string]string {
	it := uploadingRecord(uploader, ago(time.Minute))
	it["status"] = map[string]string{"S": "completed"}
	return it
}

func ownPrivateKey(who string) string {
	return "files/" + uploaderTag(who) + "/" + testFileID + ".png"
}

// uploadPrivately runs init + complete for who and returns the completed path.
func uploadPrivately(t *testing.T, svc *PresignedUploadService, ddb *condDynamo, s3f *fakeS3, who string) string {
	t.Helper()
	ctx := context.Background()

	r, err := svc.Init(ctx, testFileID, "a.png", initSize, "image/png", 0, who)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if r.S3Key != ownPrivateKey(who) || len(r.PresignedURLs) != 2 {
		t.Fatalf("init must use the private registration: %+v", r)
	}
	if priv := ddb.others[privateOf(who)]; priv == nil || priv["uploader_pubkey"]["S"] != strings.ToLower(who) {
		t.Fatalf("private registration not written: %v", ddb.others)
	}

	s3f.parts = partsUploaded(2)
	s3f.partSize = initSize / 2
	c, err := svc.Complete(ctx, testFileID, who)
	if err != nil || c.S3Key != ownPrivateKey(who) {
		t.Fatalf("complete must return the own file: %+v %v", c, err)
	}
	return c.Path
}

// Default: another uploader's completed upload is neither returned by /check or /complete nor blocks /init; the
// requester uploads its own copy and then gets that one.
func TestDefault_AnotherUploadersFileIsNotHandedOut(t *testing.T) {
	ddb := &condDynamo{item: completedRecord(ownerLC)}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)
	ctx := context.Background()

	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || r.Exists || r.S3Key != "" || r.Path != "" {
		t.Fatalf("check must not return another uploader's file: %+v %v", r, err)
	}
	if _, err := svc.Complete(ctx, testFileID, otherPK); !errors.Is(err, xerror.PresignedUploadNotFound) {
		t.Fatalf("complete must not return another uploader's file, got %v", err)
	}

	path := uploadPrivately(t, svc, ddb, s3f, otherPK)
	if ddb.get("status") != "completed" || ddb.get("uploader_pubkey") != ownerLC || ddb.get("upload_id") != "old-upload" {
		t.Fatalf("the other uploader's registration must not change: %v", ddb.item)
	}
	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || !r.Exists || r.Path != path {
		t.Fatalf("check must return the own file: %+v %v", r, err)
	}

	// The uploader of the shared registration still gets its own file
	if r, err := svc.Check(ctx, testFileID, uploaderPK); err != nil || r.S3Key != "files/"+testFileID+".png" {
		t.Fatalf("own shared file expected: %+v %v", r, err)
	}
}

// Default: a new upload goes to the uploader's private registration, also when the file_id has no registration yet,
// so nobody can store bytes under a file_id that later senders receive.
func TestDefault_NewUploadIsPrivate(t *testing.T) {
	ddb := &condDynamo{}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)
	ctx := context.Background()

	path := uploadPrivately(t, svc, ddb, s3f, uploaderPK)
	if ddb.item != nil {
		t.Fatalf("no shared registration may be created: %v", ddb.item)
	}
	if r, err := svc.Check(ctx, testFileID, uploaderPK); err != nil || r.Path != path {
		t.Fatalf("the uploader gets its own file: %+v %v", r, err)
	}
	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || r.Exists {
		t.Fatalf("another uploader gets nothing: %+v %v", r, err)
	}

	// The other uploader's own upload of the same file_id is separate
	s3f.parts = nil
	if other := uploadPrivately(t, svc, ddb, s3f, otherPK); other == path {
		t.Fatalf("the two uploads must differ: %s", other)
	}
}

// Default: a completed record without an uploader belongs to nobody and is not handed out
func TestDefault_RecordWithoutUploaderIsNotHandedOut(t *testing.T) {
	ddb := &condDynamo{item: completedRecord("")}
	svc := newBindingService(t, ddb, &fakeS3{})
	ctx := context.Background()

	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || r.Exists || r.Path != "" {
		t.Fatalf("check: %+v %v", r, err)
	}
	if _, err := svc.Complete(ctx, testFileID, otherPK); !errors.Is(err, xerror.PresignedUploadNotFound) {
		t.Fatalf("complete: %v", err)
	}
}

// CrossUserDedup: /init after another uploader completed the shared registration (e.g. completed between the
// requester's /check and /init) gives the requester a private registration instead of refusing it.
func TestCrossUser_InitAfterAnotherCompletedGetsPrivate(t *testing.T) {
	ddb := &condDynamo{item: completedRecord(ownerLC)}
	s3f := &fakeS3{}
	svc := newCrossUserService(t, ddb, s3f)

	uploadPrivately(t, svc, ddb, s3f, otherPK)
	if ddb.get("upload_id") != "old-upload" || ddb.get("uploader_pubkey") != ownerLC {
		t.Fatalf("the shared registration must not change: %v", ddb.item)
	}
}

// CrossUserDedup: the shared registration is created and completed by another uploader while the requester's /init
// runs (it read "no registration", then lost the create): the requester gets a private registration.
func TestCrossUser_SharedCompletedByAnotherDuringInitGetsPrivate(t *testing.T) {
	ddb := &condDynamo{}
	ddb.beforeGet = func(c *condDynamo) { c.item = completedRecord(ownerLC) }
	s3f := &fakeS3{}
	svc := newCrossUserService(t, ddb, s3f)

	r, err := svc.Init(context.Background(), testFileID, "a.png", initSize, "image/png", 0, otherPK)
	if err != nil || r.S3Key != ownPrivateKey(otherPK) {
		t.Fatalf("the requester must get a private registration: %+v %v", r, err)
	}
	if c := s3f.called(); strings.Count(c, "abort:") != 1 {
		t.Fatalf("the upload created for the lost shared registration must be aborted: %s", c)
	}
	if ddb.get("uploader_pubkey") != ownerLC || ddb.get("status") != "completed" {
		t.Fatalf("the shared registration must not change: %v", ddb.item)
	}
}

// CrossUserDedup + CheckOwnerOnly: another user learns that the file exists but gets no path; it is not locked out:
// /init gives it a private registration, and afterwards /check returns its own file.
func TestCrossUser_CheckOwnerOnlyNeverLocksOut(t *testing.T) {
	ddb := &condDynamo{item: completedRecord(ownerLC)}
	s3f := &fakeS3{}
	svc := newTestService(t, ddb, s3f, true, true)
	ctx := context.Background()

	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || !r.Exists || r.Path != "" {
		t.Fatalf("other: exists without path expected: %+v %v", r, err)
	}

	path := uploadPrivately(t, svc, ddb, s3f, otherPK)
	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || r.Path != path {
		t.Fatalf("other: own file expected after uploading: %+v %v", r, err)
	}
	if r, err := svc.Check(ctx, testFileID, uploaderPK); err != nil || r.S3Key != "files/"+testFileID+".png" {
		t.Fatalf("uploader: own shared file expected: %+v %v", r, err)
	}
}

// The file_id forms the clients send are accepted: 64 lower-case hex characters, optionally followed by "_thumb"
func TestFileIDFormat_ClientFormsAccepted(t *testing.T) {
	ctx := context.Background()

	for _, id := range []string{testFileID, testFileID + "_thumb"} {
		ddb := &condDynamo{}
		s3f := &fakeS3{}
		svc := newBindingService(t, ddb, s3f)

		if _, err := svc.Check(ctx, id, uploaderPK); err != nil {
			t.Fatalf("check %q: %v", id, err)
		}
		r, err := svc.Init(ctx, id, "a.jpg", initSize, "image/jpeg", 0, uploaderPK)
		if err != nil || !strings.HasSuffix(r.S3Key, "/"+id+".jpg") {
			t.Fatalf("init %q: %+v %v", id, r, err)
		}
	}
}

// Any other file_id is refused with 4700, and nothing is created for it
func TestFileIDFormat_OthersRefused(t *testing.T) {
	ctx := context.Background()

	for _, id := range []string{
		strings.ToUpper(testFileID),
		testFileID[:63],
		testFileID + "0",
		"g" + testFileID[1:],
		testFileID + "_THUMB",
		testFileID + "_thumb_thumb",
		testFileID + "_thumbx",
		testFileID + "_",
		"_thumb",
		testFileID[:63] + "_thumb",
		" " + testFileID,
		testFileID + "\n",
		testFileID + ".png",
		testFileID + "/x",
		"../" + testFileID,
		privateRecordID(testFileID, uploaderPK),
		strings.Repeat("\u0430", 64), // Cyrillic a, looks like hex
		"",
	} {
		ddb := &condDynamo{}
		s3f := &fakeS3{}
		svc := newBindingService(t, ddb, s3f)

		if _, err := svc.Check(ctx, id, uploaderPK); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("check %q: want 4700, got %v", id, err)
		}
		if _, err := svc.Init(ctx, id, "a.png", initSize, "image/png", 0, uploaderPK); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("init %q: want 4700, got %v", id, err)
		}
		if _, err := svc.Complete(ctx, id, uploaderPK); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("complete %q: want 4700, got %v", id, err)
		}
		if c := s3f.called(); c != "" || ddb.puts != 0 {
			t.Fatalf("%q: nothing may be created: S3 %s, puts %d", id, c, ddb.puts)
		}
	}
}
