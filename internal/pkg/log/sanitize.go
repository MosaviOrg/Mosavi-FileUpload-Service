package log

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/aws/smithy-go"
	"github.com/lib/pq"
)

// SafeErr returns the text of err for a log line without the details that driver, SDK and network errors carry:
//
//   - a PostgreSQL error (lib/pq) keeps only its SQLSTATE: server messages can name the database user and the database;
//   - a URL that cannot be parsed gives a fixed text: net/url quotes the whole URL, and a connection URL carries the
//     database password;
//   - an AWS error keeps the service, operation, error code, HTTP status and request id: the message of an S3 error can
//     carry the object key (a v2 download credential) or the resource ARN;
//   - a failed HTTP call drops the URL (it can carry the object key or a query string);
//   - anything else goes through Scrub (URL credentials, paths and queries, connection key=value pairs, IP addresses).
//
// Use it whenever an error from the database, Redis, S3 / DynamoDB or an HTTP call is logged.
func SafeErr(err error) string {
	if err == nil {
		return "<nil>"
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return "pq: SQLSTATE " + string(pqErr.Code) + " (" + pqErr.Code.Name() + ")"
	}
	var urlErr *url.Error
	hasURLErr := errors.As(err, &urlErr)
	if hasURLErr && urlErr.Op == "parse" {
		return "cannot parse a URL (check the configured address and credentials)"
	}
	prefix := ""
	var opErr *smithy.OperationError
	hasOpErr := errors.As(err, &opErr)
	if hasOpErr {
		prefix = "operation error " + opErr.Service() + ": " + opErr.Operation() + ", "
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		s := prefix + "api error " + apiErr.ErrorCode()
		var status interface{ HTTPStatusCode() int }
		if errors.As(err, &status) {
			s += fmt.Sprintf(", status %d", status.HTTPStatusCode())
		}
		var rid interface{ ServiceRequestID() string }
		if errors.As(err, &rid) && rid.ServiceRequestID() != "" {
			s += ", request id " + rid.ServiceRequestID()
		}
		return s
	}
	if hasURLErr && urlErr.Err != nil {
		return prefix + urlErr.Op + ": " + Scrub(urlErr.Err.Error())
	}
	if hasOpErr && opErr.Err != nil {
		return prefix + Scrub(opErr.Err.Error())
	}
	return Scrub(err.Error())
}

var (
	// scheme://[userinfo@]host[/path][?query][#fragment]: keep scheme and host. The userinfo match is greedy (up to the
	// last "@" of the token) so that a password containing "/" or "@" is removed as a whole.
	urlPattern = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.\-]*://)(?:[^\s"'<>]*@)?([^/\s"'?#<>]*)[^\s"'<>]*`)
	// key=value pairs of connection strings
	kvPattern = regexp.MustCompile(`(?i)\b(user|password|passwd|pwd|sslpassword|database|dbname|host|hostaddr|token|secret)=('[^']*'|"[^"]*"|[^\s,;]+)`)
	// PostgreSQL server messages: user "x", role "x", database "x"
	quotedNamePattern = regexp.MustCompile(`(?i)\b(user|role|database)\s+"[^"]*"`)
	// IPv4 address with an optional port
	ipv4Pattern = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`)
	// bracketed IPv6 address with an optional port, and bare IPv6 addresses with 8 groups or a "::"
	ipv6Pattern = regexp.MustCompile(`\[[0-9a-fA-F:.]+(?:%[0-9a-zA-Z]+)?\](?::\d+)?|\b(?:[0-9a-fA-F]{1,4}:){7}[0-9a-fA-F]{1,4}\b|(?:[0-9a-fA-F]{1,4})?::(?:[0-9a-fA-F]{1,4}:){0,6}[0-9a-fA-F]{1,4}\b`)
)

// Scrub removes connection details from a message: URL credentials, paths and query strings (an object path can be a
// download credential), connection key=value pairs (user, password, database, host, token, secret), quoted user /
// role / database names and IP addresses.
func Scrub(s string) string {
	s = urlPattern.ReplaceAllString(s, "$1$2")
	s = kvPattern.ReplaceAllString(s, "$1=<masked>")
	s = quotedNamePattern.ReplaceAllString(s, `$1 "<masked>"`)
	s = ipv6Pattern.ReplaceAllString(s, "<addr>")
	s = ipv4Pattern.ReplaceAllString(s, "<addr>")
	return s
}

// KeyTag is a short label of an object key for log lines: the first 12 hex characters of its SHA-256. It tells log lines
// about the same object together, but the key (a v2 download credential) cannot be recovered from it.
func KeyTag(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:6])
}

// fileIDPrefix is how many characters of a file_id FileID keeps.
const fileIDPrefix = 12

// FileID shortens a file_id (or the record id of a private registration, "<file_id>#<uploader tag>") for log lines: the
// first 12 characters, the "_thumb" suffix and "#private" for a private registration. A whole file_id must not be logged:
// the object key of a shared registration is files/<file_id><ext>, so a file_id plus a guessed extension is a download
// path. Characters other than letters, digits, "-" and "_" (from a malformed client value) become "?".
func FileID(id string) string {
	rec := ""
	if i := strings.IndexByte(id, '#'); i >= 0 {
		id, rec = id[:i], "#private"
	}
	suffix := ""
	if strings.HasSuffix(id, "_thumb") {
		id, suffix = strings.TrimSuffix(id, "_thumb"), "_thumb"
	}
	cut := ""
	if len(id) > fileIDPrefix {
		id, cut = id[:fileIDPrefix], "..."
	}
	b := []byte(id)
	for i, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			b[i] = '?'
		}
	}
	return string(b) + cut + suffix + rec
}
