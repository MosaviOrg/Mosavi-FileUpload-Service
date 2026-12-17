package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/downloadguard"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/server/http/router"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"github.com/gin-gonic/gin"
)

func newDownloadEngine(guardCfg config.DownloadGuard) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	groups := router.CreateGroups(e)
	cfg := config.Env{Basic: config.Basic{SigningKey: "test-signing-key"}, DownloadGuard: guardCfg}
	RegisterDownloadFile(DownloadFile{
		Config:   cfg,
		Route:    groups.FileV1,
		RouteV2:  groups.FileV2,
		Internal: groups.Internal,
		Guard:    downloadguard.New(downloadguard.SettingsFrom(guardCfg), downloadguard.NewMemoryStore()),
	})
	return e
}

func get(e *gin.Engine, path, pubkey string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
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

// A v1 link signature mismatch counts as a miss; v1 is counted by the trusted IP header only, and once the threshold is reached the v1 requests of that IP are banned (429) while other IPs are unaffected.
func TestV1SecretMismatchCountsAsMissAndBans(t *testing.T) {
	e := newDownloadEngine(config.DownloadGuard{Enabled: true, Enforce: true, RequestLimit: -1, MissLimit: 3, ClientIPHeader: "X-Real-IP"})
	for i := 0; i < 3; i++ {
		w := get(e, "/api/v1/download/owner/badsecret/abcdef.png", "", "X-Real-IP", "203.0.113.9")
		if w.Code != http.StatusOK { // existing behaviour: HTTP 200 + JSON error body
			t.Fatalf("mismatch %d: status %d", i, w.Code)
		}
	}
	if w := get(e, "/api/v1/download/owner/badsecret/abcdef.png", "", "X-Real-IP", "203.0.113.9"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after misses, got %d", w.Code)
	}
	if w := get(e, "/api/v1/download/owner/badsecret/abcdef.png", "", "X-Real-IP", "198.51.100.1"); w.Code != http.StatusOK {
		t.Fatalf("other ip must not be banned, got %d", w.Code)
	}
}

// The v1 gateway does not verify signatures: flooding v1 misses with a victim's Pubkey must not affect the victim (v1 does not count by Pubkey; the v2 namespace is separate).
func TestV1ForgedVictimPubkeyDoesNotBan(t *testing.T) {
	e := newDownloadEngine(config.DownloadGuard{Enabled: true, Enforce: true, RequestLimit: -1, MissLimit: 3})
	for i := 0; i < 20; i++ {
		if w := get(e, "/api/v1/download/owner/badsecret/abcdef.png", "02victim"); w.Code != http.StatusOK {
			t.Fatalf("v1 with untrusted pubkey must not be limited, got %d at %d", w.Code, i)
		}
	}
	// The victim's v2 requests are not banned (same Guard, stub handler confirms the middleware lets them through)
	g := downloadguard.New(downloadguard.SettingsFrom(config.DownloadGuard{Enabled: true, Enforce: true, MissLimit: 3}), downloadguard.NewMemoryStore())
	gin.SetMode(gin.TestMode)
	e2 := gin.New()
	e2.GET("/api/v1/download/:pubkey/:secret/:f", g.Middleware(downloadguard.RouteV1), func(c *gin.Context) { downloadguard.RecordMiss(c); c.Status(http.StatusOK) })
	e2.GET("/api/v2/download/*path", g.Middleware(downloadguard.RouteV2), func(c *gin.Context) { c.Status(http.StatusOK) })
	for i := 0; i < 20; i++ {
		get(e2, "/api/v1/download/owner/x/abcdef.png", "02victim")
	}
	if w := get(e2, "/api/v2/download/files/abc.png", "02victim"); w.Code != http.StatusOK {
		t.Fatalf("victim v2 download must stay OK, got %d", w.Code)
	}
}

// Switch off (zero-value config) = previous behaviour: a signature mismatch still returns 200 + JSON error, never 429.
func TestV1GuardDisabledKeepsBehaviour(t *testing.T) {
	e := newDownloadEngine(config.DownloadGuard{})
	for i := 0; i < 200; i++ {
		if w := get(e, "/api/v1/download/owner/badsecret/abcdef.png", "02attacker"); w.Code != http.StatusOK {
			t.Fatalf("disabled guard changed behaviour at %d: %d", i, w.Code)
		}
	}
}

// Only "file really does not exist" counts as a miss: DB / remote / S3 failures (FileHashQueryFailure, DownloadFileFailure) do not, so nobody is banned by mistake during a backend outage.
func TestRecordMissOnlyForNotFound(t *testing.T) {
	g := downloadguard.New(downloadguard.SettingsFrom(config.DownloadGuard{Enabled: true, Enforce: true, RequestLimit: -1, MissLimit: 3}), downloadguard.NewMemoryStore())
	gin.SetMode(gin.TestMode)
	e := gin.New()
	errs := map[string]error{
		"infra-db": xerror.FileHashQueryFailure,
		"infra-s3": xerror.DownloadFileFailure,
		"nf-db":    service.ErrFileHashNotFound,
		"nf-s3":    service.ErrPresignedObjectMissing,
	}
	e.GET("/api/v2/download/:kind", g.Middleware(downloadguard.RouteV2), func(c *gin.Context) {
		if err, ok := errs[c.Param("kind")]; ok {
			recordMissIf(c, err)
		}
		c.Status(http.StatusOK)
	})
	for _, kind := range []string{"infra-db", "infra-s3"} {
		for i := 0; i < 10; i++ {
			get(e, "/api/v2/download/"+kind, "02user")
		}
	}
	if w := get(e, "/api/v2/download/ok", "02user"); w.Code != http.StatusOK {
		t.Fatalf("backend failures must not ban, got %d", w.Code)
	}
	for _, kind := range []string{"nf-db", "nf-s3", "nf-db"} {
		get(e, "/api/v2/download/"+kind, "02scanner")
	}
	if w := get(e, "/api/v2/download/ok", "02scanner"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("real not-found should ban, got %d", w.Code)
	}
}
