package service

import (
	"errors"
	"strings"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/downloadguard"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
)

// ErrPresignedObjectMissing: during a v2 download S3 returned 4xx (NoSuchKey / AccessDenied when ListBucket permission is missing / invalid key, etc.).
// code / msg are the same as xerror.DownloadFileFailure, so the response seen by clients does not change; the controller uses errors.Is to detect a miss.
var ErrPresignedObjectMissing = &xerror.Error{Code: xerror.DownloadFileFailure.Code, Msg: xerror.DownloadFileFailure.Msg}

// ErrFileHashNotFound: during a v1 download the storage record really cannot be found (DB: ent NotFound; remote API: explicitly returns no record).
// code / msg are the same as xerror.FileHashQueryFailure, so the response seen by clients does not change.
var ErrFileHashNotFound = &xerror.Error{Code: xerror.FileHashQueryFailure.Code, Msg: xerror.FileHashQueryFailure.Msg}

// isFileHashNotFound treats only "really not found" as not found; DB failures, remote HTTP failures / decode failures / code != 0 do not count.
func isFileHashNotFound(err error) bool {
	return ent.IsNotFound(err) || errors.Is(err, xerror.FileHashQueryFailure)
}

// IsClientSideS3Error reports whether S3 rejected with 404 (NoSuchKey) / 400 (invalid key), i.e. the object really does not exist.
// 403 does not count: without s3:ListBucket permission a nonexistent key also returns 403, but when IAM is misconfigured every object returns 403,
// and counting it as a miss would ban users on a large scale; 429 / 5xx / network errors are S3-side or communication failures and do not count either.
func IsClientSideS3Error(err error) bool {
	var re interface{ HTTPStatusCode() int }
	if !errors.As(err, &re) {
		return false
	}
	code := re.HTTPStatusCode()
	return code == 404 || code == 400
}

// NewDownloadGuard creates the download rate limiter from the [DownloadGuard] configuration. With Enabled=false the middleware passes requests straight through.
func NewDownloadGuard(cfg config.Env) *downloadguard.Guard {
	s := downloadguard.SettingsFrom(cfg.DownloadGuard)
	var store downloadguard.Store
	storeName := "memory"
	if strings.EqualFold(cfg.DownloadGuard.Store, "redis") && s.Enabled {
		// The client of infra.Redis is not shared (it retries and has a 3 second read timeout); a separate fail-fast client is created.
		store = downloadguard.NewRedisStore(infra.NewFailFastRedisClient(cfg, s.StoreTimeout))
		storeName = "redis"
	} else {
		store = downloadguard.NewMemoryStore()
	}
	log.Infof("[downloadguard] enabled=%v, enforce=%v, store=%s, request=%d/%s, miss=%d/%s, ban=%s, ipHeader=%q",
		s.Enabled, s.Enforce, storeName, s.RequestLimit, s.RequestWindow, s.MissLimit, s.MissWindow, s.Ban, s.ClientIPHeader)
	return downloadguard.New(s, store)
}
