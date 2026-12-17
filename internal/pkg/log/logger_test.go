package log

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/lib/pq"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestParseLevel(t *testing.T) {
	cases := map[string]zapcore.Level{
		"": zapcore.InfoLevel, "info": zapcore.InfoLevel, "DEBUG": zapcore.DebugLevel, " warn ": zapcore.WarnLevel,
		"warning": zapcore.WarnLevel, "error": zapcore.ErrorLevel,
	}
	for in, want := range cases {
		got, err := ParseLevel(in)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if got, err := ParseLevel("verbose"); err == nil || got != zapcore.InfoLevel {
		t.Errorf("unknown level: got %v, %v; want info and an error", got, err)
	}
}

// JSON lines at the configured level; a stack trace only on ERROR.
func TestNewLoggerJSONLevelAndStack(t *testing.T) {
	var buf bytes.Buffer
	l, err := newLogger("warn", "", zapcore.AddSync(&buf))
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hidden")
	l.Warn("shown")
	l.Error("failed")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines (warn, error), got %d: %s", len(lines), buf.String())
	}
	var warn, failed map[string]interface{}
	if err := json.Unmarshal([]byte(lines[0]), &warn); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &failed); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if warn["level"] != "warn" || warn["msg"] != "shown" {
		t.Errorf("warn line = %v", warn)
	}
	if _, ok := warn["stacktrace"]; ok {
		t.Error("WARN line must not carry a stack trace")
	}
	if _, ok := failed["stacktrace"]; !ok {
		t.Error("ERROR line must carry a stack trace")
	}
	for _, k := range []string{"ts", "caller"} {
		if _, ok := warn[k]; !ok {
			t.Errorf("key %q missing", k)
		}
	}
}

func TestNewLoggerFormats(t *testing.T) {
	var buf bytes.Buffer
	l, err := newLogger("", FormatConsole, zapcore.AddSync(&buf))
	if err != nil {
		t.Fatal(err)
	}
	l.Info("hello")
	if strings.HasPrefix(buf.String(), "{") || !strings.Contains(buf.String(), "INFO") {
		t.Errorf("console line = %q", buf.String())
	}
	if _, err := newLogger("", "xml", zapcore.AddSync(&buf)); err == nil {
		t.Error("unknown format must return an error")
	}
}

func TestRecoveredLogsPanicWithStack(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	defer SetLoggerForTest(zap.New(core).Sugar())()
	func() {
		defer func() {
			if r := recover(); r != nil {
				Recovered("panic recovered in test", r, zap.String("route", "/x"))
			}
		}()
		panic("boom")
	}()
	entries := logs.All()
	if len(entries) != 1 || entries[0].Level != zapcore.ErrorLevel {
		t.Fatalf("want one ERROR entry, got %v", entries)
	}
	m := entries[0].ContextMap()
	if m["panic"] != "boom" || m["route"] != "/x" {
		t.Errorf("fields = %v", m)
	}
	if st, _ := m["stacktrace"].(string); !strings.Contains(st, "TestRecoveredLogsPanicWithStack") {
		t.Errorf("stack of the panicking goroutine missing: %q", st)
	}
}

func TestLimiter(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	defer SetLoggerForTest(zap.New(core).Sugar())()
	now := time.Unix(1_700_000_000, 0)
	l := NewLimiter(time.Minute)
	l.now = func() time.Time { return now }

	l.Errorf("store down %d", 1)
	l.Errorf("store down %d", 2)
	l.Warnf("store down %d", 3)
	now = now.Add(61 * time.Second)
	l.Errorf("store down %d", 4)

	entries := logs.All()
	want := []struct {
		level zapcore.Level
		msg   string
	}{
		{zapcore.ErrorLevel, "store down 1"},
		{zapcore.DebugLevel, "store down 2"},
		{zapcore.DebugLevel, "store down 3"},
		{zapcore.ErrorLevel, "store down 4 (2 similar lines since the previous one were written at DEBUG)"},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries", len(entries))
	}
	for i, w := range want {
		if entries[i].Level != w.level || entries[i].Message != w.msg {
			t.Errorf("entry %d = %v %q, want %v %q", i, entries[i].Level, entries[i].Message, w.level, w.msg)
		}
	}
}

// Test values are built from parts so that secret scanners do not take them for real credentials.
var (
	testUser = "svc" + "user"
	testPass = "p@ss/w?rd%" + ":x#y"
)

func TestSafeErrPostgres(t *testing.T) {
	err := fmt.Errorf("query: %w", &pq.Error{Code: "28P01", Message: `password authentication failed for user "` + testUser + `"`})
	got := SafeErr(err)
	if got != "pq: SQLSTATE 28P01 (invalid_password)" {
		t.Errorf("SafeErr = %q", got)
	}
}

// A connection URL that net/url cannot parse: the *url.Error quotes the whole URL, password included.
func TestSafeErrURLParseError(t *testing.T) {
	for _, pass := range []string{"pw" + "%zz" + "q", "pw" + ":4x/" + "rest"} {
		raw := "postgres://" + testUser + ":" + pass + "@db.internal:5432/files"
		_, perr := url.Parse(raw)
		if perr == nil {
			t.Fatalf("expected a parse error for %q", pass)
		}
		got := SafeErr(fmt.Errorf("open: %w", perr))
		if strings.Contains(got, pass) || strings.Contains(got, "zz") || strings.Contains(got, "4x") || strings.Contains(got, testUser) {
			t.Errorf("SafeErr leaks the URL: %q", got)
		}
	}
}

// An S3 error keeps operation, code, status and request id; the message (which can carry the key / ARN) is dropped.
func TestSafeErrAWS(t *testing.T) {
	const key = "files/0a1b2c/secret-object.mp4"
	apiErr := &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied for arn:aws:s3:::bucket/" + key}
	err := &smithy.OperationError{
		ServiceID:     "S3",
		OperationName: "GetObject",
		Err: &awshttp.ResponseError{
			ResponseError: &smithyhttp.ResponseError{
				Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 403}},
				Err:      apiErr,
			},
			RequestID: "REQ123",
		},
	}
	got := SafeErr(fmt.Errorf("failed to open: %w", err))
	want := "operation error S3: GetObject, api error AccessDenied, status 403, request id REQ123"
	if got != want {
		t.Errorf("SafeErr = %q, want %q", got, want)
	}
}

// A transport failure of an SDK call: the *url.Error names the request URL, whose path is the object key.
func TestSafeErrTransportDropsURL(t *testing.T) {
	const key = "files/0a1b2c/secret-object.mp4"
	err := &smithy.OperationError{
		ServiceID:     "S3",
		OperationName: "HeadObject",
		Err: &url.Error{Op: "Head", URL: "https://bucket.s3.example.com/" + key + "?x-id=HeadObject",
			Err: &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 443}, Err: errors.New("connection refused")}},
	}
	got := SafeErr(err)
	if strings.Contains(got, "secret-object") || strings.Contains(got, "10.1.2.3") || strings.Contains(got, "x-id") {
		t.Errorf("SafeErr leaks: %q", got)
	}
	if !strings.HasPrefix(got, "operation error S3: HeadObject, Head: dial tcp") {
		t.Errorf("SafeErr = %q", got)
	}
}

func TestScrub(t *testing.T) {
	in := "connect to postgres://" + testUser + ":" + testPass + "@db.internal:5432/files?sslmode=require failed; " +
		"host=db.internal user=" + testUser + " password='" + testPass + "' dbname=files; " +
		`role "` + testUser + `" does not exist; dial tcp 192.168.10.20:5432 and [fe80::1]:6379; ` +
		"GET https://bucket.example.com/files/abc/key.pdf?X-Amz-Signature=deadbeef"
	got := Scrub(in)
	for _, leak := range []string{testUser, "p@ss", "w?rd", "192.168.10.20", "fe80::1", "key.pdf", "X-Amz-Signature", "/files"} {
		if strings.Contains(got, leak) {
			t.Errorf("Scrub leaves %q in %q", leak, got)
		}
	}
	for _, keep := range []string{"postgres://db.internal:5432", "https://bucket.example.com", "host=<masked>", `role "<masked>"`, "<addr>"} {
		if !strings.Contains(got, keep) {
			t.Errorf("Scrub lost %q: %q", keep, got)
		}
	}
	if SafeErr(nil) != "<nil>" {
		t.Error("SafeErr(nil)")
	}
}

func TestFileID(t *testing.T) {
	full := strings.Repeat("ab", 32)
	cases := map[string]string{
		full:                                   "abababababab...",
		full + "_thumb":                        "abababababab..._thumb",
		full + "#" + strings.Repeat("c", 32):   "abababababab...#private",
		"short":                                "short",
		"bad id/with\"chars\nand more of them": "bad?id?with?...",
	}
	for in, want := range cases {
		if got := FileID(in); got != want {
			t.Errorf("FileID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKeyTag(t *testing.T) {
	const key = "files/0a1b2c/secret-object.mp4"
	tag := KeyTag(key)
	if len(tag) != 12 || strings.Contains(tag, "secret") || tag != KeyTag(key) || tag == KeyTag(key+"x") {
		t.Errorf("KeyTag = %q", tag)
	}
}
