// Package downloadguard provides rate limiting and miss-based banning for the download endpoints.
//
//   - Identities are counted / banned separately per route class (namespaces v1: / v2:; v1 counts and misses never affect v2):
//     v2 (verified by the gateway): Pubkey request header + trusted IP header;
//     v1 (the gateway does not verify signatures, so the Pubkey header can be forged): trusted IP header only, never Pubkey; otherwise an attacker could ban a victim by flooding misses
//     with the victim's Pubkey.
//   - The trusted IP header (ClientIPHeader) must be a header the gateway overwrites (a client-supplied header of the same name must be replaced by the gateway);
//     if the value contains several entries the rightmost is used (written by the proxy closest to this service). When unset, no per-IP counting. Requests without any identity are neither counted nor blocked.
//   - Requests: more than RequestLimit within RequestWindowSec seconds -> 429 for the rest of the window.
//   - Misses (file not found / v1 signature mismatch): MissLimit reached within MissWindowSec seconds -> banned for BanSec seconds (429 meanwhile).
//   - Enabled=false: the middleware passes everything through and counts nothing. Enforce=false: only log, never block (observe mode).
//   - Any store error lets the request through (fail-open), so a Redis outage does not affect normal downloads.
package downloadguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
)

const (
	DefaultRequestLimit     = 1200
	DefaultRequestWindowSec = 60
	DefaultMissLimit        = 100
	DefaultMissWindowSec    = 600
	DefaultBanSec           = 900
	// DefaultStoreTimeout is the upper bound of each store call. On timeout the request is let through (fail-open), so a Redis outage does not slow down downloads.
	DefaultStoreTimeout = 100 * time.Millisecond
	// storeBreak is the circuit-breaker duration: after storeBreakAfter consecutive store failures, the store is skipped for this long (requests are let through),
	// so that every request does not wait for the full timeout while Redis is unreachable.
	storeBreak = 5 * time.Second
	// storeBreakAfter is how many consecutive real store failures (timeouts / connection errors, etc.) open the breaker. A single failure only lets the current request through.
	storeBreakAfter = 5

	ctxKey = "downloadguard.state"
)

// Store is the storage for counters and bans. Implementations must be safe for concurrent use.
type Store interface {
	// Incr increments the counter by 1 and returns the count in the current window and the time left in the window. The window starts at the first count of the key and resets after window.
	Incr(ctx context.Context, key string, window time.Duration) (int64, time.Duration, error)
	// Ban bans the key until d from now.
	Ban(ctx context.Context, key string, d time.Duration) error
	// BannedFor returns the remaining ban duration, 0 = not banned.
	BannedFor(ctx context.Context, key string) (time.Duration, error)
}

type Settings struct {
	Enabled        bool
	Enforce        bool
	RequestLimit   int // <=0 unlimited
	RequestWindow  time.Duration
	MissLimit      int // <=0 never ban
	MissWindow     time.Duration
	Ban            time.Duration
	ClientIPHeader string
	StoreTimeout   time.Duration
}

// SettingsFrom converts the configuration into effective values (0 -> default, negative -> disable the item).
func SettingsFrom(c config.DownloadGuard) Settings {
	s := Settings{
		Enabled:        c.Enabled,
		Enforce:        c.Enforce,
		RequestLimit:   orDefault(c.RequestLimit, DefaultRequestLimit),
		RequestWindow:  time.Duration(orDefault(c.RequestWindowSec, DefaultRequestWindowSec)) * time.Second,
		MissLimit:      orDefault(c.MissLimit, DefaultMissLimit),
		MissWindow:     time.Duration(orDefault(c.MissWindowSec, DefaultMissWindowSec)) * time.Second,
		Ban:            time.Duration(orDefault(c.BanSec, DefaultBanSec)) * time.Second,
		ClientIPHeader: strings.TrimSpace(c.ClientIPHeader),
		StoreTimeout:   time.Duration(c.StoreTimeoutMs) * time.Millisecond,
	}
	if s.StoreTimeout <= 0 {
		s.StoreTimeout = DefaultStoreTimeout
	}
	if s.RequestWindow <= 0 {
		s.RequestWindow = DefaultRequestWindowSec * time.Second
	}
	if s.MissWindow <= 0 {
		s.MissWindow = DefaultMissWindowSec * time.Second
	}
	if s.Ban <= 0 {
		s.Ban = DefaultBanSec * time.Second
	}
	return s
}

func orDefault(v, d int) int {
	if v == 0 {
		return d
	}
	return v
}

type Guard struct {
	s     Settings
	store Store

	lastStoreErrLog atomic.Int64 // unix seconds, at most one store-error log per minute
	breakUntil      atomic.Int64 // unix nanoseconds, the store is skipped (requests let through) until then
	consecFails     atomic.Int32 // consecutive store failures, reset by a single success
	now             func() time.Time
}

func New(s Settings, store Store) *Guard {
	return &Guard{s: s, store: store, now: time.Now}
}

// storeCtx returns the context of a store call with a timeout; while the breaker is open it returns ok=false (let the request through).
// It does not inherit the request's cancellation: a client disconnect (context.Canceled) must not interrupt counting, nor be treated as a store failure that opens the breaker.
func (g *Guard) storeCtx(parent context.Context) (context.Context, context.CancelFunc, bool) {
	if g.now().UnixNano() < g.breakUntil.Load() {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), g.s.StoreTimeout)
	return ctx, cancel, true
}

// storeOK marks a successful store call: resets the consecutive failure count.
func (g *Guard) storeOK() { g.consecFails.Store(0) }

func (g *Guard) Enabled() bool { return g != nil && g.s.Enabled && g.store != nil }

type state struct {
	g   *Guard
	ids []string
}

// RouteClass is the route class: it decides whether the Pubkey header can be trusted, and is the namespace of counters / bans.
type RouteClass string

const (
	// RouteV1 is /api/v1/download/*: the gateway does not verify signatures, the Pubkey header is not trusted.
	RouteV1 RouteClass = "v1"
	// RouteV2 is /api/v2/download/*: the gateway's requestVerifyHandler has verified the signature (sign matches Pubkey).
	RouteV2 RouteClass = "v2"
)

// Middleware is mounted on the public download routes. Internal routes (/api/v2/internal) do not use it, so RecordMiss in the handler has no effect.
func (g *Guard) Middleware(class RouteClass) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !g.Enabled() {
			c.Next()
			return
		}
		ids := g.identities(c, class)
		if len(ids) == 0 {
			c.Next()
			return
		}
		c.Set(ctxKey, &state{g: g, ids: ids})
		// In observe mode check only logs (one line when the limit is exceeded) and does not block.
		if retry := g.check(c.Request.Context(), ids); retry > 0 && g.s.Enforce {
			reject(c, retry)
			return
		}
		c.Next()
	}
}

// RecordMiss records one miss (file not found / signature mismatch). It does nothing when the request did not pass the middleware (switch off, internal route, no identity).
func RecordMiss(c *gin.Context) {
	v, ok := c.Get(ctxKey)
	if !ok {
		return
	}
	st, ok := v.(*state)
	if !ok || st == nil || st.g == nil {
		return
	}
	st.g.recordMiss(c.Request.Context(), st.ids)
}

func reject(c *gin.Context, retry time.Duration) {
	secs := int(retry / time.Second)
	if retry%time.Second != 0 {
		secs++
	}
	if secs < 1 {
		secs = 1
	}
	c.Header("Retry-After", strconv.Itoa(secs))
	c.AbortWithStatusJSON(http.StatusTooManyRequests, res.Result[any]{
		Code: xerror.DownloadRateLimited.Code,
		Msg:  xerror.DownloadRateLimited.Msg,
	})
}

// check returns how long the caller must wait (0 = let through): the remaining ban time while banned, or the remaining window time when the request limit is exceeded.
func (g *Guard) check(parent context.Context, ids []string) time.Duration {
	ctx, cancel, ok := g.storeCtx(parent)
	if !ok {
		return 0
	}
	defer cancel()
	for _, id := range ids {
		left, err := g.store.BannedFor(ctx, banKey(id))
		if err != nil {
			g.storeErr(err)
			return 0
		}
		g.storeOK()
		if left > 0 {
			return left
		}
	}
	if g.s.RequestLimit <= 0 {
		return 0
	}
	var wait time.Duration
	for _, id := range ids {
		n, ttl, err := g.store.Incr(ctx, reqKey(id), g.s.RequestWindow)
		if err != nil {
			g.storeErr(err)
			return 0
		}
		g.storeOK()
		if n > int64(g.s.RequestLimit) {
			// Log only when the limit has just been exceeded, to avoid flooding the log during an attack
			if n == int64(g.s.RequestLimit)+1 {
				log.Warnf("[downloadguard] request limit exceeded: %s, limit=%d/%s, enforce=%v", describeID(id), g.s.RequestLimit, g.s.RequestWindow, g.s.Enforce)
			}
			if ttl <= 0 {
				ttl = g.s.RequestWindow
			}
			if ttl > wait {
				wait = ttl
			}
		}
	}
	return wait
}

func (g *Guard) recordMiss(parent context.Context, ids []string) {
	if g.s.MissLimit <= 0 {
		return
	}
	ctx, cancel, ok := g.storeCtx(parent)
	if !ok {
		return
	}
	defer cancel()
	for _, id := range ids {
		n, _, err := g.store.Incr(ctx, missKey(id), g.s.MissWindow)
		if err != nil {
			g.storeErr(err)
			return
		}
		g.storeOK()
		if n < int64(g.s.MissLimit) {
			continue
		}
		// Log once when the threshold is reached; afterwards every miss renews the ban (also making up for a failed earlier Ban).
		if n == int64(g.s.MissLimit) {
			log.Warnf("[downloadguard] miss limit reached, banning: %s, misses=%d/%s, ban=%s, enforce=%v", describeID(id), n, g.s.MissWindow, g.s.Ban, g.s.Enforce)
		}
		if !g.s.Enforce {
			continue
		}
		if err := g.store.Ban(ctx, banKey(id), g.s.Ban); err != nil {
			g.storeErr(err)
			return
		}
	}
}

// storeErr handles a store error: the current request is let through; only storeBreakAfter consecutive real failures (timeouts / connection errors, etc.) open the breaker for storeBreak.
// context.Canceled does not count (the store ctx no longer inherits request cancellation, and if it occurs it is not treated as a store failure). At most one log per minute.
func (g *Guard) storeErr(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	now := g.now()
	opened := false
	if g.consecFails.Add(1) >= storeBreakAfter {
		g.consecFails.Store(0)
		g.breakUntil.Store(now.Add(storeBreak).UnixNano())
		opened = true
	}
	last := g.lastStoreErrLog.Load()
	if now.Unix()-last < 60 || !g.lastStoreErrLog.CompareAndSwap(last, now.Unix()) {
		return
	}
	log.Warnf("[downloadguard] store error (fail-open, breaker opened=%v): %s", opened, log.SafeErr(err))
}

// describeID names a counting identity in a log line: its route class, its kind (pubkey or IP) and a short prefix of
// its digest, enough to tell repeated lines about the same caller apart. The digest of an IP address is not logged
// in full (the IPv4 space is small enough to reverse an unsalted digest).
func describeID(id string) string {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 {
		return "identity=unknown"
	}
	ref := parts[2]
	if len(ref) > 8 {
		ref = ref[:8]
	}
	if parts[1] == "ip" {
		ref = "-"
	}
	return "route=" + parts[0] + ", identity=" + parts[1] + ", ref=" + ref
}

// identities returns the counting identities of this request (hashed, fixed length, prefixed with the route class).
func (g *Guard) identities(c *gin.Context, class RouteClass) []string {
	var ids []string
	ns := string(class) + ":"
	if class == RouteV2 {
		if pk := strings.TrimSpace(c.GetHeader("Pubkey")); pk != "" {
			ids = append(ids, ns+"pk:"+digest(strings.ToLower(pk)))
		}
	}
	if h := g.s.ClientIPHeader; h != "" {
		v := c.GetHeader(h)
		if i := strings.LastIndexByte(v, ','); i >= 0 {
			v = v[i+1:]
		}
		if ip := net.ParseIP(strings.TrimSpace(v)); ip != nil && isPublic(ip) {
			ids = append(ids, ns+"ip:"+digest(ip.String()))
		}
	}
	return ids
}

func isPublic(ip net.IP) bool {
	return !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

func reqKey(id string) string  { return "req:" + id }
func missKey(id string) string { return "miss:" + id }
func banKey(id string) string  { return "ban:" + id }
