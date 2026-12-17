package downloadguard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	pkA = "02aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pkB = "02bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newMem(c *clock) *MemoryStore {
	m := NewMemoryStore()
	m.now = c.now
	return m
}

// engine: /dl/:name simulates a v2 download, /v1/:name simulates a v1 download; a name starting with "miss" records a miss.
// /internal/:name does not use the middleware (like /api/v2/internal).
func engine(g *Guard) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	h := func(c *gin.Context) {
		if strings.HasPrefix(c.Param("name"), "miss") {
			RecordMiss(c)
			c.JSON(http.StatusOK, gin.H{"code": 4630})
			return
		}
		c.String(http.StatusOK, "file")
	}
	e.GET("/dl/:name", g.Middleware(RouteV2), h)
	e.HEAD("/dl/:name", g.Middleware(RouteV2), h)
	e.GET("/v1/:name", g.Middleware(RouteV1), h)
	e.GET("/internal/:name", h)
	return e
}

func do(e *gin.Engine, method, path, pubkey string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if pubkey != "" {
		req.Header.Set("Pubkey", pubkey)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func settings(enabled, enforce bool) Settings {
	return SettingsFrom(config.DownloadGuard{
		Enabled: enabled, Enforce: enforce,
		RequestLimit: 5, RequestWindowSec: 60,
		MissLimit: 3, MissWindowSec: 600, BanSec: 900,
	})
}

func TestDefaults(t *testing.T) {
	s := SettingsFrom(config.DownloadGuard{})
	if s.Enabled || s.Enforce {
		t.Fatal("zero config must be disabled")
	}
	if s.RequestLimit != 1200 || s.RequestWindow != time.Minute || s.MissLimit != 100 || s.MissWindow != 10*time.Minute || s.Ban != 15*time.Minute {
		t.Fatalf("unexpected defaults: %+v", s)
	}
	s = SettingsFrom(config.DownloadGuard{RequestLimit: -1, MissLimit: -1})
	if s.RequestLimit > 0 || s.MissLimit > 0 {
		t.Fatalf("negative must disable: %+v", s)
	}
}

// Switch off = previous behaviour: nothing is blocked, however many requests / misses.
func TestDisabledIsNoop(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	e := engine(New(settings(false, true), newMem(c)))
	for i := 0; i < 50; i++ {
		if w := do(e, http.MethodGet, "/dl/miss1", pkA); w.Code != http.StatusOK {
			t.Fatalf("disabled guard blocked request %d: %d", i, w.Code)
		}
	}
	// A nil Guard is also safe
	var g *Guard
	if g.Enabled() {
		t.Fatal("nil guard enabled")
	}
}

func TestRequestLimitPerPubkey(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	e := engine(New(settings(true, true), newMem(c)))
	for i := 0; i < 5; i++ {
		if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	w := do(e, http.MethodHead, "/dl/f", pkA)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("6th request should be 429, got %d", w.Code)
	}
	if w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "4690") {
		t.Fatalf("429 must carry Retry-After and code 4690: %v %s", w.Header(), w.Body.String())
	}
	// Other users are not affected
	if w := do(e, http.MethodGet, "/dl/f", pkB); w.Code != http.StatusOK {
		t.Fatalf("other pubkey blocked: %d", w.Code)
	}
	// Recovers after the window
	c.advance(61 * time.Second)
	if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusOK {
		t.Fatalf("after window should pass: %d", w.Code)
	}
}

func TestMissBanAndUnban(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	s := settings(true, true)
	s.RequestLimit = 0 // look at misses only
	e := engine(New(s, newMem(c)))
	for i := 0; i < 3; i++ {
		if w := do(e, http.MethodGet, "/dl/miss"+string(rune('a'+i)), pkA); w.Code != http.StatusOK {
			t.Fatalf("miss %d: %d", i, w.Code)
		}
	}
	// 3 misses reached -> banned, even existing files get 429
	w := do(e, http.MethodGet, "/dl/exists", pkA)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("banned pubkey should get 429, got %d", w.Code)
	}
	if ra := w.Header().Get("Retry-After"); ra != "900" {
		t.Fatalf("Retry-After = %q, want 900", ra)
	}
	if w := do(e, http.MethodGet, "/dl/exists", pkB); w.Code != http.StatusOK {
		t.Fatalf("other pubkey blocked: %d", w.Code)
	}
	// Unbanned when the ban expires
	c.advance(899 * time.Second)
	if w := do(e, http.MethodGet, "/dl/exists", pkA); w.Code != http.StatusTooManyRequests {
		t.Fatalf("still banned expected, got %d", w.Code)
	}
	c.advance(2 * time.Second)
	if w := do(e, http.MethodGet, "/dl/exists", pkA); w.Code != http.StatusOK {
		t.Fatalf("should be unbanned, got %d", w.Code)
	}
}

// Observe mode: does not block, only logs; the log does not contain the raw pubkey.
func TestObserveModeLogsOnly(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	defer log.SetLoggerForTest(zap.New(core).Sugar())()

	c := &clock{t: time.Unix(1_700_000_000, 0)}
	e := engine(New(settings(true, false), newMem(c)))
	for i := 0; i < 20; i++ {
		if w := do(e, http.MethodGet, "/dl/miss", pkA); w.Code != http.StatusOK {
			t.Fatalf("observe mode must not block, got %d at %d", w.Code, i)
		}
	}
	var sawMiss, sawRate bool
	for _, entry := range logs.All() {
		if strings.Contains(entry.Message, "miss limit reached") {
			sawMiss = true
		}
		if strings.Contains(entry.Message, "request limit exceeded") {
			sawRate = true
		}
		if strings.Contains(entry.Message, pkA) || strings.Contains(entry.Message, pkA[2:20]) {
			t.Fatalf("log contains raw pubkey: %s", entry.Message)
		}
	}
	if !sawMiss || !sawRate {
		t.Fatalf("expected would-block logs, miss=%v rate=%v", sawMiss, sawRate)
	}
	// Exceeding the limit is logged once, not on every request
	if n := logs.FilterMessageSnippet("request limit exceeded").Len(); n != 1 {
		t.Fatalf("rate log count = %d, want 1", n)
	}
}

// Requests without an identity (no Pubkey, no IP header configured) are not counted; internal routes do not go through the middleware.
func TestNoIdentityAndInternalRoute(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	e := engine(New(settings(true, true), newMem(c)))
	for i := 0; i < 20; i++ {
		if w := do(e, http.MethodGet, "/dl/miss", ""); w.Code != http.StatusOK {
			t.Fatalf("anonymous blocked at %d: %d", i, w.Code)
		}
		if w := do(e, http.MethodGet, "/internal/miss", pkA); w.Code != http.StatusOK {
			t.Fatalf("internal route blocked at %d: %d", i, w.Code)
		}
	}
	if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusOK {
		t.Fatalf("internal-route misses must not count: %d", w.Code)
	}
}

// When an IP header is configured, counting is by public IP; private / invalid values are not counted.
func TestClientIPHeader(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	s := settings(true, true)
	s.ClientIPHeader = "X-Real-IP"
	e := engine(New(s, newMem(c)))
	for i := 0; i < 5; i++ {
		do(e, http.MethodGet, "/dl/f", "", "X-Real-IP", "203.0.113.7")
	}
	if w := do(e, http.MethodGet, "/dl/f", "", "X-Real-IP", "203.0.113.7"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("ip limit expected 429, got %d", w.Code)
	}
	// Changing pubkey from the same IP is still stopped by the IP dimension
	if w := do(e, http.MethodGet, "/dl/f", pkB, "X-Real-IP", "203.0.113.7"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("rotating pubkey on same ip should still be limited, got %d", w.Code)
	}
	for i := 0; i < 10; i++ {
		if w := do(e, http.MethodGet, "/dl/f", "", "X-Real-IP", "10.0.65.10"); w.Code != http.StatusOK {
			t.Fatalf("private ip must not be counted: %d", w.Code)
		}
		if w := do(e, http.MethodGet, "/dl/f", "", "X-Real-IP", "not-an-ip"); w.Code != http.StatusOK {
			t.Fatalf("invalid ip must not be counted: %d", w.Code)
		}
	}
}

type failingStore struct{}

func (failingStore) Incr(context.Context, string, time.Duration) (int64, time.Duration, error) {
	return 0, 0, errors.New("down")
}
func (failingStore) Ban(context.Context, string, time.Duration) error { return errors.New("down") }
func (failingStore) BannedFor(context.Context, string) (time.Duration, error) {
	return 0, errors.New("down")
}

// Requests are let through on store failure (fail-open).
func TestStoreErrorFailsOpen(t *testing.T) {
	e := engine(New(settings(true, true), failingStore{}))
	for i := 0; i < 20; i++ {
		if w := do(e, http.MethodGet, "/dl/miss", pkA); w.Code != http.StatusOK {
			t.Fatalf("store error must fail open: %d", w.Code)
		}
	}
}

func TestMemoryStoreBounded(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	m := newMem(c)
	m.maxKeys = 10
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		if _, _, err := m.Incr(ctx, "k"+string(rune(i)), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.counts) > 10 {
		t.Fatalf("counts not bounded: %d", len(m.counts))
	}
}

func TestRedisStore(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewUniversalClient(&redis.UniversalOptions{Addrs: []string{mr.Addr()}})
	defer rc.Close()
	s := NewRedisStore(rc)
	ctx := context.Background()

	for i := int64(1); i <= 3; i++ {
		n, ttl, err := s.Incr(ctx, "req:x", time.Minute)
		if err != nil || n != i || ttl <= 0 || ttl > time.Minute {
			t.Fatalf("incr %d: n=%d err=%v", i, n, err)
		}
	}
	if ttl := mr.TTL("fus:dlguard:req:x"); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("window ttl not set: %v", ttl)
	}
	mr.FastForward(61 * time.Second)
	if n, _, _ := s.Incr(ctx, "req:x", time.Minute); n != 1 {
		t.Fatalf("window should reset, n=%d", n)
	}

	if d, err := s.BannedFor(ctx, "ban:x"); err != nil || d != 0 {
		t.Fatalf("not banned expected: %v %v", d, err)
	}
	if err := s.Ban(ctx, "ban:x", 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.BannedFor(ctx, "ban:x"); d <= 14*time.Minute {
		t.Fatalf("ban ttl: %v", d)
	}
	mr.FastForward(16 * time.Minute)
	if d, _ := s.BannedFor(ctx, "ban:x"); d != 0 {
		t.Fatalf("ban should expire: %v", d)
	}

	// Guard + Redis: two Guard instances (equivalent to two service instances) share the counters
	st := settings(true, true)
	st.RequestLimit = 0
	e1 := engine(New(st, s))
	e2 := engine(New(st, s))
	do(e1, http.MethodGet, "/dl/miss1", pkA)
	do(e2, http.MethodGet, "/dl/miss2", pkA)
	do(e1, http.MethodGet, "/dl/miss3", pkA)
	if w := do(e2, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusTooManyRequests {
		t.Fatalf("shared redis ban expected on other instance, got %d", w.Code)
	}
}

// The v1 gateway does not verify signatures: flooding misses with a victim's Pubkey must not ban the victim (v1 does not use Pubkey as identity, and v1 counts do not affect v2).
func TestV1ForgedPubkeyCannotBanVictim(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	e := engine(New(settings(true, true), newMem(c)))
	for i := 0; i < 50; i++ {
		if w := do(e, http.MethodGet, "/v1/miss", pkA); w.Code != http.StatusOK {
			t.Fatalf("v1 without trusted ip must not be limited (pubkey untrusted), got %d at %d", w.Code, i)
		}
	}
	if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusOK {
		t.Fatalf("victim v2 download must stay OK, got %d", w.Code)
	}
}

// Same IP: a v1 miss ban does not affect v2 (separate namespaces).
func TestV1BanDoesNotAffectV2(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	s := settings(true, true)
	s.RequestLimit = 0
	s.ClientIPHeader = "X-Real-IP"
	e := engine(New(s, newMem(c)))
	for i := 0; i < 3; i++ {
		do(e, http.MethodGet, "/v1/miss", "", "X-Real-IP", "203.0.113.7")
	}
	if w := do(e, http.MethodGet, "/v1/f", "", "X-Real-IP", "203.0.113.7"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("v1 ip should be banned, got %d", w.Code)
	}
	if w := do(e, http.MethodGet, "/dl/f", pkA, "X-Real-IP", "203.0.113.7"); w.Code != http.StatusOK {
		t.Fatalf("v2 on same ip must not be affected by v1 ban, got %d", w.Code)
	}
}

// Forged IP headers: when unset no IP header is counted; when set only that header is trusted (not X-Forwarded-For) and with several values the rightmost is used,
// so an attacker putting a victim's IP in front only gets counted on their own (gateway-appended) IP: no framing the victim, no evasion.
func TestForgedIPHeader(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	s := settings(true, true)
	s.RequestLimit = 0

	// ClientIPHeader not configured: a client-supplied X-Real-IP is not trusted
	e := engine(New(s, newMem(c)))
	for i := 0; i < 10; i++ {
		do(e, http.MethodGet, "/v1/miss", "", "X-Real-IP", "198.51.100.1")
	}
	if w := do(e, http.MethodGet, "/v1/f", "", "X-Real-IP", "198.51.100.1"); w.Code != http.StatusOK {
		t.Fatalf("unconfigured ip header must be ignored, got %d", w.Code)
	}

	s.ClientIPHeader = "X-Real-IP"
	e = engine(New(s, newMem(c)))
	// Forging only X-Forwarded-For has no effect (not counted, and no framing)
	for i := 0; i < 10; i++ {
		do(e, http.MethodGet, "/v1/miss", "", "X-Forwarded-For", "198.51.100.1")
	}
	if w := do(e, http.MethodGet, "/v1/f", "", "X-Real-IP", "198.51.100.1"); w.Code != http.StatusOK {
		t.Fatalf("X-Forwarded-For must not be trusted, victim got %d", w.Code)
	}
	// Attacker 203.0.113.9 puts the victim's IP in front: it is counted against the rightmost attacker IP
	for i := 0; i < 3; i++ {
		do(e, http.MethodGet, "/v1/miss", "", "X-Real-IP", "198.51.100.1, 203.0.113.9")
	}
	if w := do(e, http.MethodGet, "/v1/f", "", "X-Real-IP", "198.51.100.1"); w.Code != http.StatusOK {
		t.Fatalf("victim ip framed by prepended value, got %d", w.Code)
	}
	if w := do(e, http.MethodGet, "/v1/f", "", "X-Real-IP", "203.0.113.9"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("attacker ip should be banned, got %d", w.Code)
	}
}

// Blocking store (e.g. unresponsive Redis): each call waits at most StoreTimeout and the request is let through; after errors the store is not called while the breaker is open.
type blockingStore struct{ calls atomic.Int32 }

func (b *blockingStore) Incr(ctx context.Context, _ string, _ time.Duration) (int64, time.Duration, error) {
	b.calls.Add(1)
	<-ctx.Done()
	return 0, 0, ctx.Err()
}
func (b *blockingStore) Ban(ctx context.Context, _ string, _ time.Duration) error {
	b.calls.Add(1)
	<-ctx.Done()
	return ctx.Err()
}
func (b *blockingStore) BannedFor(ctx context.Context, _ string) (time.Duration, error) {
	b.calls.Add(1)
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestStoreTimeoutAndBreaker(t *testing.T) {
	st := &blockingStore{}
	s := settings(true, true)
	s.StoreTimeout = 50 * time.Millisecond
	g := New(s, st)
	e := engine(g)

	// Consecutive failures below storeBreakAfter: the store is called every time, waits at most the timeout each time, and the request is let through
	for i := 0; i < storeBreakAfter; i++ {
		start := time.Now()
		if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusOK {
			t.Fatalf("store timeout must fail open, got %d", w.Code)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Fatalf("request delayed %v by hung store", d)
		}
		if int(st.calls.Load()) != i+1 {
			t.Fatalf("store must be called before breaker opens: calls=%d at %d", st.calls.Load(), i)
		}
	}
	calls := st.calls.Load()
	// storeBreakAfter consecutive failures reached -> breaker open: the store is no longer called, requests are let through immediately
	start := time.Now()
	for i := 0; i < 20; i++ {
		if w := do(e, http.MethodGet, "/dl/miss", pkA); w.Code != http.StatusOK {
			t.Fatalf("breaker open must pass, got %d", w.Code)
		}
	}
	if st.calls.Load() != calls {
		t.Fatalf("store called during breaker: %d -> %d", calls, st.calls.Load())
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("breaker requests too slow: %v", d)
	}
	// The store is called again after the breaker expires
	g.now = func() time.Time { return time.Now().Add(storeBreak + time.Second) }
	do(e, http.MethodGet, "/dl/f", pkA)
	if st.calls.Load() == calls {
		t.Fatal("store should be retried after breaker")
	}
}

// A failure followed by a success: the breaker does not open and the consecutive failure count is reset.
type failNStore struct {
	*MemoryStore
	fail  int
	calls int
}

func (f *failNStore) BannedFor(ctx context.Context, key string) (time.Duration, error) {
	f.calls++
	if f.fail > 0 {
		f.fail--
		return 0, errors.New("dial tcp: connection refused")
	}
	return f.MemoryStore.BannedFor(ctx, key)
}

func TestSingleFailureDoesNotBreak(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	st := &failNStore{MemoryStore: newMem(c)}
	g := New(settings(true, true), st)
	e := engine(g)
	// 4 failures, 1 success, 4 more failures: never 5 in a row, so the breaker does not open
	for _, n := range []int{4, 0, 4} {
		st.fail = n
		for i := 0; i < max(n, 1); i++ {
			do(e, http.MethodGet, "/dl/f", pkB)
		}
	}
	if g.breakUntil.Load() != 0 {
		t.Fatal("breaker must not open without 5 consecutive failures")
	}
	before := st.calls
	do(e, http.MethodGet, "/dl/f", pkB)
	if st.calls != before+1 {
		t.Fatal("store must still be called")
	}
}

// Client disconnects (request ctx already cancelled): store calls are unaffected, counting continues, and the breaker does not open.
func TestClientCancelDoesNotBreakOrSkipCounting(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	g := New(settings(true, true), newMem(c))
	e := engine(g)
	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/dl/f", nil).WithContext(ctx)
		req.Header.Set("Pubkey", pkA)
		e.ServeHTTP(httptest.NewRecorder(), req)
	}
	if g.breakUntil.Load() != 0 || g.consecFails.Load() != 0 {
		t.Fatal("client cancel must not count as store failure")
	}
	// Cancelled requests are counted too: the 6th request exceeds the limit of 5
	if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusTooManyRequests {
		t.Fatalf("canceled requests must still be counted, got %d", w.Code)
	}
}

// A store returning context.Canceled (from any source) is not counted as a store failure either.
type canceledStore struct{ *MemoryStore }

func (*canceledStore) BannedFor(context.Context, string) (time.Duration, error) {
	return 0, context.Canceled
}

func TestCanceledErrorIgnoredByBreaker(t *testing.T) {
	g := New(settings(true, true), &canceledStore{MemoryStore: NewMemoryStore()})
	e := engine(g)
	for i := 0; i < 20; i++ {
		do(e, http.MethodGet, "/dl/f", pkA)
	}
	if g.breakUntil.Load() != 0 {
		t.Fatal("context.Canceled must not open breaker")
	}
}

// When Redis is unreachable (port closed): fail fast and let the request through.
func TestRedisDownFailsFast(t *testing.T) {
	mr := miniredis.RunT(t)
	addr := mr.Addr()
	mr.Close()
	rc := redis.NewUniversalClient(&redis.UniversalOptions{Addrs: []string{addr}, MaxRetries: -1, ContextTimeoutEnabled: true,
		DialTimeout: 100 * time.Millisecond, ReadTimeout: 100 * time.Millisecond, WriteTimeout: 100 * time.Millisecond, PoolTimeout: 100 * time.Millisecond})
	defer rc.Close()
	e := engine(New(settings(true, true), NewRedisStore(rc)))
	start := time.Now()
	for i := 0; i < 5; i++ {
		if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusOK {
			t.Fatalf("redis down must fail open, got %d", w.Code)
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("redis down delayed requests: %v", d)
	}
}

// After a failed Ban, the next miss tries to ban again (n >= MissLimit).
type flakyBanStore struct {
	*MemoryStore
	failBans int
}

func (f *flakyBanStore) Ban(ctx context.Context, key string, d time.Duration) error {
	if f.failBans > 0 {
		f.failBans--
		return errors.New("ban failed")
	}
	return f.MemoryStore.Ban(ctx, key, d)
}

func TestBanRetriedAfterFailure(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	st := &flakyBanStore{MemoryStore: newMem(c), failBans: 1}
	s := settings(true, true)
	s.RequestLimit = 0
	g := New(s, st)
	g.now = c.now
	e := engine(g)
	for i := 0; i < 3; i++ { // the 3rd reaches the threshold, Ban fails -> breaker opens
		do(e, http.MethodGet, "/dl/miss", pkA)
	}
	c.advance(storeBreak + time.Second)
	if w := do(e, http.MethodGet, "/dl/miss", pkA); w.Code != http.StatusOK { // 4th miss, ban again
		t.Fatalf("4th miss: %d", w.Code)
	}
	if w := do(e, http.MethodGet, "/dl/f", pkA); w.Code != http.StatusTooManyRequests {
		t.Fatalf("should be banned after retried Ban, got %d", w.Code)
	}
}

// Retry-After is the time left in the window.
func TestRetryAfterIsRemaining(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	e := engine(New(settings(true, true), newMem(c)))
	do(e, http.MethodGet, "/dl/f", pkA)
	c.advance(20 * time.Second)
	for i := 0; i < 4; i++ {
		do(e, http.MethodGet, "/dl/f", pkA)
	}
	w := do(e, http.MethodGet, "/dl/f", pkA)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "40" {
		t.Fatalf("want 429 Retry-After 40, got %d %q", w.Code, w.Header().Get("Retry-After"))
	}
}

// describeID names the route class and the kind of identity; the digest of an IP address is never logged.
func TestDescribeID(t *testing.T) {
	ipID := "v1:ip:" + digest("203.0.113.7")
	pkID := "v2:pk:" + digest(pkA)
	if got := describeID(ipID); got != "route=v1, identity=ip, ref=-" {
		t.Errorf("describeID(ip) = %q", got)
	}
	got := describeID(pkID)
	if got != "route=v2, identity=pk, ref="+digest(pkA)[:8] || strings.Contains(got, pkA) {
		t.Errorf("describeID(pk) = %q", got)
	}
	if describeID("garbage") != "identity=unknown" {
		t.Error("malformed id")
	}
}
