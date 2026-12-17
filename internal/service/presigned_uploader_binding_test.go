package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
)

// A registration is bound to its uploader: only it may resume / complete it, and nobody takes it over. Another uploader
// of the same file_id gets a private registration of its own.

// condDynamo is a fake DynamoDB keyed by file_id: item is the record of testFileID (the shared registration), others
// holds every other record. It supports GetItem / PutItem / UpdateItem and evaluates conditions of the
// ConditionExpression forms this service uses (`a = :b AND ...`, attribute_not_exists(file_id)).
type condDynamo struct {
	mu        sync.Mutex
	item      map[string]map[string]string // attr -> {"S": v} / {"N": v}
	others    map[string]map[string]map[string]string
	puts      int
	updates   []string
	beforeGet func(c *condDynamo) // used after GetItem and before the next write to simulate a concurrent change (called under the lock)
	getGate   *sync.WaitGroup     // when non-nil: every GetItem waits before returning until all participants have read (simulates concurrent reads of the same old state)
}

var condClause = regexp.MustCompile(`^\s*([#\w]+)\s*=\s*(:\w+)\s*$`)

func (f *condDynamo) load(id string) map[string]map[string]string {
	if id == testFileID {
		return f.item
	}
	return f.others[id]
}

func (f *condDynamo) store(id string, it map[string]map[string]string) {
	if id == testFileID {
		f.item = it
		return
	}
	if f.others == nil {
		f.others = map[string]map[string]map[string]string{}
	}
	f.others[id] = it
}

func (f *condDynamo) check(item map[string]map[string]string, cond string, names map[string]string, values map[string]map[string]string) bool {
	if cond == "" {
		return true
	}
	if strings.TrimSpace(cond) == "attribute_not_exists(file_id)" {
		return item == nil
	}
	if item == nil {
		return false
	}
	for _, c := range strings.Split(cond, " AND ") {
		m := condClause.FindStringSubmatch(c)
		if m == nil {
			panic("unsupported condition: " + c)
		}
		attr := m[1]
		if n, ok := names[attr]; ok {
			attr = n
		}
		have, ok := item[attr]
		if !ok || have["S"] != values[m[2]]["S"] {
			return false
		}
	}
	return true
}

func (f *condDynamo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var in struct {
		Key                       map[string]map[string]string
		Item                      map[string]map[string]string
		ConditionExpression       string
		UpdateExpression          string
		ExpressionAttributeNames  map[string]string
		ExpressionAttributeValues map[string]map[string]string
	}
	_ = json.Unmarshal(body, &in)
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func() {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"com.amazonaws.dynamodb.v20120810#ConditionalCheckFailedException","message":"The conditional request failed"}`))
	}
	switch target := r.Header.Get("X-Amz-Target"); {
	case strings.HasSuffix(target, ".GetItem"):
		if it := f.load(in.Key["file_id"]["S"]); it == nil {
			_, _ = w.Write([]byte(`{}`))
		} else {
			_ = json.NewEncoder(w).Encode(map[string]any{"Item": it})
		}
		if f.beforeGet != nil {
			hook := f.beforeGet
			f.beforeGet = nil
			hook(f)
		}
		if gate := f.getGate; gate != nil {
			// Only the first GetItem of each participant waits
			f.mu.Unlock()
			gate.Done()
			gate.Wait()
			f.mu.Lock()
			f.getGate = nil
		}
	case strings.HasSuffix(target, ".PutItem"):
		id := in.Item["file_id"]["S"]
		if !f.check(f.load(id), in.ConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
			fail()
			return
		}
		f.store(id, in.Item)
		f.puts++
		_, _ = w.Write([]byte(`{}`))
	case strings.HasSuffix(target, ".UpdateItem"):
		item := f.load(in.Key["file_id"]["S"])
		if !f.check(item, in.ConditionExpression, in.ExpressionAttributeNames, in.ExpressionAttributeValues) {
			fail()
			return
		}
		set := strings.TrimPrefix(strings.Split(in.UpdateExpression, " REMOVE ")[0], "SET ")
		for _, a := range strings.Split(set, ",") {
			m := condClause.FindStringSubmatch(a)
			attr := m[1]
			if n, ok := in.ExpressionAttributeNames[attr]; ok {
				attr = n
			}
			item[attr] = in.ExpressionAttributeValues[m[2]]
		}
		f.updates = append(f.updates, set)
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *condDynamo) get(attr string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.item[attr]["S"]
}

// fakeS3 records S3 calls; ListParts returns parts (part number -> last modified time).
type fakeS3 struct {
	mu         sync.Mutex
	calls      []string
	parts      map[int]time.Time
	creates    int
	onComplete func()
	// Content-Type sent with each CreateMultipartUpload (the type stored on the object)
	createTypes []string
	// partSize is the size ListParts reports for every part; 0 = 5 MiB
	partSize int64
	// pageSize > 0 makes ListParts return at most that many parts per page (like S3's 1000)
	pageSize int
	// omitSize makes ListParts list the parts without a <Size> element
	omitSize bool
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.creates++
		id := fmt.Sprintf("new-upload-%d", f.creates)
		f.calls = append(f.calls, "create")
		f.createTypes = append(f.createTypes, r.Header.Get("Content-Type"))
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><UploadId>` + id + `</UploadId></InitiateMultipartUploadResult>`))
	case r.Method == http.MethodGet && q.Has("uploadId"):
		f.calls = append(f.calls, "listparts:"+q.Get("uploadId"))
		size := f.partSize
		if size == 0 {
			size = 5242880
		}
		numbers := make([]int, 0, len(f.parts))
		marker, _ := strconv.Atoi(q.Get("part-number-marker"))
		for n := range f.parts {
			if n > marker {
				numbers = append(numbers, n)
			}
		}
		sort.Ints(numbers)
		truncated := false
		if f.pageSize > 0 && len(numbers) > f.pageSize {
			numbers, truncated = numbers[:f.pageSize], true
		}
		var b strings.Builder
		for _, n := range numbers {
			sizeElem := fmt.Sprintf("<Size>%d</Size>", size)
			if f.omitSize {
				sizeElem = ""
			}
			fmt.Fprintf(&b, `<Part><PartNumber>%d</PartNumber><ETag>"e%d"</ETag><LastModified>%s</LastModified>%s</Part>`, n, n, f.parts[n].UTC().Format(time.RFC3339), sizeElem)
		}
		next := ""
		if truncated {
			next = fmt.Sprintf(`<NextPartNumberMarker>%d</NextPartNumberMarker>`, numbers[len(numbers)-1])
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><ListPartsResult><Bucket>bucket</Bucket><Key>k</Key><UploadId>` + q.Get("uploadId") + `</UploadId><IsTruncated>` + strconv.FormatBool(truncated) + `</IsTruncated>` + next + b.String() + `</ListPartsResult>`))
	case r.Method == http.MethodPost && q.Has("uploadId"):
		f.calls = append(f.calls, "complete:"+q.Get("uploadId"))
		if f.onComplete != nil {
			f.onComplete()
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><ETag>"x"</ETag></CompleteMultipartUploadResult>`))
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		f.calls = append(f.calls, "abort:"+q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
	default:
		f.calls = append(f.calls, "unexpected:"+r.Method+" "+r.URL.RawQuery)
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (f *fakeS3) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func uploadingRecord(uploader string, updatedAt string) map[string]map[string]string {
	it := map[string]map[string]string{
		"file_id":     {"S": testFileID},
		"s3_key":      {"S": "files/" + testFileID + ".png"},
		"status":      {"S": "uploading"},
		"upload_id":   {"S": "old-upload"},
		"total_parts": {"N": "2"},
	}
	if updatedAt != "" {
		it["updated_at"] = map[string]string{"S": updatedAt}
	}
	if uploader != "" {
		it["uploader_pubkey"] = map[string]string{"S": uploader}
	}
	return it
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

const initSize = 6 << 20 // 2 parts with MinPartSize 5MiB

var ownerLC = strings.ToLower(uploaderPK)

// newBindingService is the service with the default settings (deduplication per uploader only).
func newBindingService(t *testing.T, ddb *condDynamo, s3f *fakeS3) *PresignedUploadService {
	t.Helper()
	return newTestService(t, ddb, s3f, false, false)
}

// newCrossUserService is the service with CrossUserDedup.
func newCrossUserService(t *testing.T, ddb *condDynamo, s3f *fakeS3) *PresignedUploadService {
	t.Helper()
	return newTestService(t, ddb, s3f, true, false)
}

func initAs(svc *PresignedUploadService, who string) (string, int, error) {
	r, err := svc.Init(context.Background(), testFileID, "a.png", initSize, "image/png", 0, who)
	if err != nil {
		return "", 0, err
	}
	return r.UploadID, len(r.PresignedURLs), nil
}

// The private registration another uploader gets for testFileID
func privateOf(who string) string { return privateRecordID(testFileID, who) }

func TestInit_ForeignUploaderGetsPrivateRegistration(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord(ownerLC, ago(time.Minute))}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)

	id, n, err := initAs(svc, otherPK)
	if err != nil || id != "new-upload-1" || n != 2 {
		t.Fatalf("another uploader should get its own upload: %s %d %v", id, n, err)
	}
	// The owner's upload is not listed, aborted or resumed for someone else
	if c := s3f.called(); c != "create" {
		t.Fatalf("only a new upload may be created, S3 calls: %s", c)
	}
	if ddb.get("upload_id") != "old-upload" || ddb.get("uploader_pubkey") != ownerLC {
		t.Fatalf("shared registration must not change: %v", ddb.item)
	}
	priv := ddb.others[privateOf(otherPK)]
	if priv == nil || priv["uploader_pubkey"]["S"] != strings.ToLower(otherPK) || priv["upload_id"]["S"] != "new-upload-1" {
		t.Fatalf("private registration not written: %v", ddb.others)
	}
	if key := priv["s3_key"]["S"]; key != "files/"+uploaderTag(otherPK)+"/"+testFileID+".png" {
		t.Fatalf("private object key %q", key)
	}

	// The same uploader again: resumes its private upload
	s3f.parts = map[int]time.Time{1: time.Now()}
	if id, n, err := initAs(svc, otherPK); err != nil || id != "new-upload-1" || n != 1 {
		t.Fatalf("private upload should resume: %s %d %v", id, n, err)
	}
}

// Without the Pubkey header there is nobody to bind a registration to
func TestInit_AnonymousRefused(t *testing.T) {
	ddb := &condDynamo{}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)

	for _, who := range []string{"", "   "} {
		if _, _, err := initAs(svc, who); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("anonymous init should be refused with 4700, got %v", err)
		}
	}
	if c := s3f.called(); c != "" || ddb.puts != 0 {
		t.Fatalf("nothing may be created: S3 %s, puts %d", c, ddb.puts)
	}
}

// File ids with "#" or "/" could address a private registration or another key layout
func TestReservedCharactersInFileIDRefused(t *testing.T) {
	ddb := &condDynamo{}
	svc := newBindingService(t, ddb, &fakeS3{})
	ctx := context.Background()

	for _, id := range []string{privateOf(uploaderPK), "a/b", "#"} {
		if _, err := svc.Init(ctx, id, "a.png", initSize, "image/png", 0, uploaderPK); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("init %q: got %v", id, err)
		}
		if _, err := svc.Check(ctx, id, uploaderPK); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("check %q: got %v", id, err)
		}
		if _, err := svc.Complete(ctx, id, uploaderPK); !errors.Is(err, xerror.PresignedBadRequest) {
			t.Fatalf("complete %q: got %v", id, err)
		}
	}
}

func TestInit_OwnerResumesAndTouches(t *testing.T) {
	old := ago(90 * time.Minute)
	ddb := &condDynamo{item: uploadingRecord(ownerLC, old)}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)

	id, n, err := initAs(svc, uploaderPK) // a different letter case also counts as the same user
	if err != nil || id != "old-upload" || n != 2 {
		t.Fatalf("owner should resume old upload: %s %d %v", id, n, err)
	}
	if c := s3f.called(); c != "listparts:old-upload" {
		t.Fatalf("unexpected S3 calls: %s", c)
	}
	if ddb.get("updated_at") == old {
		t.Fatalf("owner resume must refresh updated_at")
	}
}

// A registration without an uploader belongs to nobody: it is not resumed for anyone
func TestInit_RecordWithoutUploaderIsNotResumed(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord("", ago(time.Minute))}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)

	if id, _, err := initAs(svc, otherPK); err != nil || id != "new-upload-1" {
		t.Fatalf("requester should get a private upload: %s %v", id, err)
	}
	if c := s3f.called(); c != "create" || ddb.get("upload_id") != "old-upload" {
		t.Fatalf("record without uploader must not be resumed or replaced: S3 %s", c)
	}
}

// However long another uploader's upload has been idle, it is never taken over
func TestInit_IdleForeignUploadIsNeverTakenOver(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord(ownerLC, ago(72*time.Hour))}
	s3f := &fakeS3{parts: map[int]time.Time{1: time.Now().Add(-72 * time.Hour)}}
	svc := newBindingService(t, ddb, s3f)

	if id, _, err := initAs(svc, otherPK); err != nil || id != "new-upload-1" {
		t.Fatalf("requester should get a private upload: %s %v", id, err)
	}
	if c := s3f.called(); strings.Contains(c, "old-upload") {
		t.Fatalf("the idle upload must not be touched: %s", c)
	}
	if ddb.get("uploader_pubkey") != ownerLC || ddb.get("upload_id") != "old-upload" || ddb.puts != 1 {
		t.Fatalf("shared registration must stay the owner's: %v (puts %d)", ddb.item, ddb.puts)
	}

	// The owner can still resume its upload
	if id, _, err := initAs(svc, uploaderPK); err != nil || id != "old-upload" {
		t.Fatalf("owner should resume: %s %v", id, err)
	}
}

// With CrossUserDedup, two uploaders start the same file_id at the same time: one gets the shared registration, the
// other a private one; neither upload is lost or shared.
func TestInit_ConcurrentFirstUploadsOneSharedOnePrivate(t *testing.T) {
	ddb := &condDynamo{}
	s3f := &fakeS3{}
	svc := newCrossUserService(t, ddb, s3f)
	uploaders := []string{uploaderPK, otherPK}

	// Both requests first read "no record" (their GetItem calls wait for each other), then both try to create it
	gate := &sync.WaitGroup{}
	gate.Add(len(uploaders))
	ddb.getGate = gate
	start := make(chan struct{})
	var wg sync.WaitGroup
	ids := make([]string, len(uploaders))
	errs := make([]error, len(uploaders))
	for i, who := range uploaders {
		wg.Add(1)
		go func(i int, who string) {
			defer wg.Done()
			<-start
			ids[i], _, errs[i] = initAs(svc, who)
		}(i, who)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("uploader %d: %v", i, err)
		}
	}
	shared := ddb.get("uploader_pubkey")
	var privateOwner string
	for _, who := range uploaders {
		if !strings.EqualFold(who, shared) {
			privateOwner = who
		}
	}
	priv := ddb.others[privateOf(privateOwner)]
	if shared == "" || priv == nil || priv["uploader_pubkey"]["S"] != strings.ToLower(privateOwner) {
		t.Fatalf("expected one shared and one private registration: shared=%s others=%v", shared, ddb.others)
	}
	if ids[0] == ids[1] || ddb.get("upload_id") == priv["upload_id"]["S"] {
		t.Fatalf("the two uploads must differ: %v", ids)
	}
	// The loser's first upload (created for the shared registration) is aborted
	if c := s3f.called(); strings.Count(c, "abort:") != 1 {
		t.Fatalf("exactly one orphan upload must be aborted: %s", c)
	}
}

func TestComplete_ForeignRefused(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord(ownerLC, ago(time.Minute))}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)

	if _, err := svc.Complete(context.Background(), testFileID, otherPK); !errors.Is(err, xerror.PresignedUploadNotFound) {
		t.Fatalf("foreign complete should be refused, got %v", err)
	}
	if c := s3f.called(); c != "" {
		t.Fatalf("no S3 calls for a foreign complete, got %s", c)
	}
	// The user themselves: parts not all uploaded -> enters the normal flow and reports incomplete
	if _, err := svc.Complete(context.Background(), testFileID, uploaderPK); err == nil || !strings.Contains(err.Error(), "not all parts uploaded") {
		t.Fatalf("owner complete should proceed to part check, got %v", err)
	}
}

func TestComplete_OwnerMarksCompletedConditionally(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord(ownerLC, ago(time.Minute))}
	s3f := &fakeS3{parts: map[int]time.Time{1: time.Now(), 2: time.Now()}}
	svc := newBindingService(t, ddb, s3f)

	c, err := svc.Complete(context.Background(), testFileID, uploaderPK)
	if err != nil || c.Path == "" || ddb.get("status") != "completed" {
		t.Fatalf("owner complete should succeed: %+v %v status=%s", c, err, ddb.get("status"))
	}
}

func TestComplete_RecordReplacedDuringCompleteIsNotMarked(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord(ownerLC, ago(time.Minute))}
	s3f := &fakeS3{parts: map[int]time.Time{1: time.Now(), 2: time.Now()}}
	// During S3 complete the record is replaced by someone else's new upload
	s3f.onComplete = func() {
		ddb.mu.Lock()
		ddb.item["upload_id"] = map[string]string{"S": "someone-else"}
		ddb.item["uploader_pubkey"] = map[string]string{"S": strings.ToLower(otherPK)}
		ddb.mu.Unlock()
	}
	svc := newBindingService(t, ddb, s3f)

	if _, err := svc.Complete(context.Background(), testFileID, uploaderPK); !errors.Is(err, xerror.PresignedUploadNotFound) {
		t.Fatalf("must not mark a replaced record completed, got %v", err)
	}
	if ddb.get("status") != "uploading" {
		t.Fatalf("replaced record must stay uploading, got %s", ddb.get("status"))
	}
}

// A private upload is completed for its uploader only, and the shared registration is not touched
func TestComplete_PrivateRegistration(t *testing.T) {
	ddb := &condDynamo{item: uploadingRecord(ownerLC, ago(time.Minute))}
	s3f := &fakeS3{}
	svc := newBindingService(t, ddb, s3f)
	ctx := context.Background()

	if _, _, err := initAs(svc, otherPK); err != nil {
		t.Fatal(err)
	}
	s3f.parts = map[int]time.Time{1: time.Now(), 2: time.Now()}
	s3f.partSize = initSize / 2 // the declared size

	c, err := svc.Complete(ctx, testFileID, otherPK)
	if err != nil || c.Path != "/api/v2/download/files/"+uploaderTag(otherPK)+"/"+testFileID+".png" {
		t.Fatalf("private upload should complete with its own path: %+v %v", c, err)
	}
	if !strings.Contains(s3f.called(), "complete:new-upload-1") || strings.Contains(s3f.called(), "complete:old-upload") {
		t.Fatalf("only the private upload may be completed: %s", s3f.called())
	}
	if ddb.others[privateOf(otherPK)]["status"]["S"] != "completed" || ddb.get("status") != "uploading" {
		t.Fatalf("private record completed, shared untouched expected")
	}

	// Check: the private uploader sees its own file; a third user does not (the shared upload is unfinished)
	if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || !r.Exists || r.Path != c.Path {
		t.Fatalf("own private file expected: %+v %v", r, err)
	}
	third := "04" + strings.Repeat("d", 64)
	if r, err := svc.Check(ctx, testFileID, third); err != nil || r.Exists {
		t.Fatalf("third user must not see a private file: %+v %v", r, err)
	}

	// A third user cannot complete either registration
	if _, err := svc.Complete(ctx, testFileID, third); !errors.Is(err, xerror.PresignedUploadNotFound) {
		t.Fatalf("third user complete: %v", err)
	}
}

// When both exist, an uploader gets its own file rather than the shared one; with CrossUserDedup everybody else gets
// the shared one, by default nobody else gets anything.
func TestCheck_OwnPrivateFileBeforeShared(t *testing.T) {
	shared := uploadingRecord(ownerLC, ago(time.Minute))
	shared["status"] = map[string]string{"S": "completed"}
	priv := uploadingRecord(strings.ToLower(otherPK), ago(time.Minute))
	priv["file_id"] = map[string]string{"S": privateOf(otherPK)}
	priv["s3_key"] = map[string]string{"S": "files/" + uploaderTag(otherPK) + "/" + testFileID + ".png"}
	priv["status"] = map[string]string{"S": "completed"}
	ddb := &condDynamo{item: shared, others: map[string]map[string]map[string]string{privateOf(otherPK): priv}}
	third := "04" + strings.Repeat("d", 64)
	ctx := context.Background()

	for _, crossUser := range []bool{false, true} {
		svc := newTestService(t, ddb, &fakeS3{}, crossUser, false)

		if r, err := svc.Check(ctx, testFileID, otherPK); err != nil || r.S3Key != priv["s3_key"]["S"] {
			t.Fatalf("crossUser=%v: own private file expected: %+v %v", crossUser, r, err)
		}
		if c, err := svc.Complete(ctx, testFileID, otherPK); err != nil || c.S3Key != priv["s3_key"]["S"] {
			t.Fatalf("crossUser=%v: complete must return the own private file: %+v %v", crossUser, c, err)
		}
		if r, err := svc.Check(ctx, testFileID, uploaderPK); err != nil || r.S3Key != "files/"+testFileID+".png" {
			t.Fatalf("crossUser=%v: the shared uploader gets its own file: %+v %v", crossUser, r, err)
		}

		r, err := svc.Check(ctx, testFileID, third)
		if crossUser && (err != nil || r.S3Key != "files/"+testFileID+".png") {
			t.Fatalf("others get the shared file (deduplication): %+v %v", r, err)
		}
		if !crossUser && (err != nil || r.Exists || r.S3Key != "") {
			t.Fatalf("by default others get nothing: %+v %v", r, err)
		}
	}
}
