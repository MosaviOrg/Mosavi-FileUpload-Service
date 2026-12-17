package infra

import (
	"context"
	"database/sql"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/lib/pq"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// Values with every character that breaks a hand-built URL, built from parts so that secret scanners do not take
// them for real credentials.
var (
	dsnTestUser = "file" + "@svc:x"
	dsnTestPass = "p@ss/w?rd%" + "2F:#&=" + "zz"
)

// The password (and the user) reach lib/pq unchanged, whatever characters they contain.
func TestPostgresDSNRoundTrip(t *testing.T) {
	c := config.DB{Host: "db.internal", Port: "5432", User: dsnTestUser, Password: dsnTestPass, Name: "files",
		SSLMode: "require", Timezone: "Asia/Tokyo"}
	kv, err := pq.ParseURL(postgresDSN(c, "app"))
	if err != nil {
		t.Fatalf("lib/pq cannot parse the DSN: %s", log.SafeErr(err))
	}
	for _, want := range []string{
		"password='" + dsnTestPass + "'",
		"user='" + dsnTestUser + "'",
		"host='db.internal'", "port='5432'", "dbname='files'", "sslmode='require'",
		"timezone='Asia/Tokyo'", "search_path='app'",
	} {
		if !strings.Contains(kv, want) {
			t.Errorf("parsed DSN lacks %q", want)
		}
	}
}

func TestPostgresDSNOptionalParts(t *testing.T) {
	kv, err := pq.ParseURL(postgresDSN(config.DB{Host: "localhost", User: "u", Password: "p", Name: "files"}, ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"port=", "sslmode=", "timezone=", "search_path="} {
		if strings.Contains(kv, absent) {
			t.Errorf("empty setting %q should be left out: %s", absent, kv)
		}
	}
}

// A failed connection gives an error whose logged form names neither the password, the user nor the address.
func TestConnectErrorLoggedWithoutSecrets(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close() // nothing listens there any more: the connection is refused
	c := config.DB{Host: "127.0.0.1", Port: strconv.Itoa(addr.Port), User: dsnTestUser, Password: dsnTestPass,
		Name: "files", SSLMode: "disable"}

	db, err := sql.Open("postgres", postgresDSN(c, ""))
	if err != nil {
		t.Fatalf("open: %s", log.SafeErr(err))
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = db.PingContext(ctx)
	if err == nil {
		t.Fatal("expected a connection error")
	}
	got := log.SafeErr(err)
	for _, leak := range []string{dsnTestPass, "p@ss", "w?rd", dsnTestUser, "127.0.0.1"} {
		if strings.Contains(got, leak) {
			t.Errorf("logged error contains %q: %s", leak, got)
		}
	}
}

// go-redis' own lines go through the service logger, without the server address.
func TestRedisLoggerScrubs(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	defer log.SetLoggerForTest(zap.New(core).Sugar())()
	redisLogger{}.Printf(context.Background(), "redis: connection pool: failed to dial after %d attempts: %s", 5, "dial tcp 10.0.3.4:6379: connect: connection refused")
	entries := logs.All()
	if len(entries) != 1 || entries[0].Level != zapcore.WarnLevel {
		t.Fatalf("want one WARN entry, got %v", entries)
	}
	if strings.Contains(entries[0].Message, "10.0.3.4") || !strings.Contains(entries[0].Message, "failed to dial after 5 attempts") {
		t.Errorf("message = %q", entries[0].Message)
	}
}
