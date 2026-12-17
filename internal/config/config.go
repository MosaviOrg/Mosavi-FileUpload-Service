package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/spf13/viper"
)

var EnvConfig = Env{}

type Env struct {
	Sql             DB
	Redis           Redis
	Basic           Basic
	Aws             Aws
	PresignedUpload PresignedUpload
	Remote          Remote
	DownloadGuard   DownloadGuard
}

// DownloadGuard: rate limiting and miss-based banning for the download endpoints.
// When env.toml has no [DownloadGuard] section, all values are zero: Enabled=false, i.e. the guard is off.
type DownloadGuard struct {
	// Master switch. When false, nothing is counted or blocked.
	Enabled bool
	// false = observe mode: only log what "would have been blocked" without blocking; true returns 429.
	Enforce bool
	// Counter store: "redis" uses the Redis from the [Redis] section (counters shared across instances); any other value / empty = in-process (each instance counts on its own).
	Store string
	// Request limit per identity within RequestWindowSec seconds (including HEAD / Range chunk requests). 0 = default 1200; <0 = unlimited.
	RequestLimit     int
	RequestWindowSec int // 0 = default 60
	// An identity that reaches MissLimit misses (file not found / v1 signature mismatch) within MissWindowSec seconds is banned for BanSec seconds.
	// MissLimit 0 = default 100; <0 = never ban.
	MissLimit     int
	MissWindowSec int // 0 = default 600
	BanSec        int // 0 = default 900
	// Header carrying the real client IP, overwritten by the gateway (e.g. X-Real-IP; the gateway must replace any client-supplied header of the same name, otherwise it can be forged).
	// If the value contains several entries, the rightmost is used. v1 routes are counted by this header only (the v1 gateway does not verify signatures, so the Pubkey header is not trusted). Empty = no per-IP counting:
	// if the gateway does not set trusted_proxies, the ClientIP seen by this service is only an internal address, and counting by it would treat all users as one.
	ClientIPHeader string
	// Timeout of each counter-store call, in milliseconds. 0 = default 100. On timeout / error the current request is let through;
	// after 5 consecutive failures the store is skipped for 5 seconds. A client disconnect does not count as a failure (store calls do not inherit the request's cancellation).
	StoreTimeoutMs int
}

type Basic struct {
	// Gin mode: "debug", "test" or "release". Also picks the log format: console lines for "debug", JSON otherwise.
	Env string
	// Log level: "debug", "info" (default), "warn" or "error". The environment variable LOG_LEVEL overrides it.
	LogLevel    string
	HttpAddress string
	SigningKey  string
	// Signing of the remote file-info API calls (used only when Remote.Mode is "api"); see README "Remote file-info API".
	MossApiBaseUrl       string
	MossApiRequestToken  string
	MossApiTimeStampPath string
	MossApiRequestPubkey string
	MossApiRequestPrikey string
}

func (b *Basic) IsRelease() bool {
	return b.Env == "release"
}

func (b *Basic) IsDebug() bool {
	return b.Env == "debug"
}

func (b *Basic) IsTest() bool {
	return b.Env == "test"
}

type DB struct {
	Host     string
	User     string
	Password string
	Name     string
	Path     string
	Port     string
	SSLMode  string
	Timezone string
}

type Redis struct {
	Host     string
	Port     string
	Password string
	DB       int
	TLS      bool
}

type Aws struct {
	AwsAccessKey       string
	AwsSecretAccessKey string
	// AwsRegion is the region of the S3 bucket when Remote.Mode is "db". Empty = the AWS SDK's standard resolution
	// (AWS_REGION / AWS_DEFAULT_REGION / shared config); start-up fails when no region can be resolved.
	AwsRegion string
}

type PresignedUpload struct {
	Bucket string
	// Region of the bucket and of the DynamoDB table. Empty = the AWS SDK's standard resolution (AWS_REGION / AWS_DEFAULT_REGION /
	// shared config); when Bucket is set, start-up fails if no region can be resolved.
	Region             string
	AwsAccessKey       string
	AwsSecretAccessKey string
	DynamoDBTable      string
	MaxFileSize        int64
	MinPartSize        int64
	MaxTotalParts      int
	PresignExpiry      int
	// false (default): uploads are deduplicated only per uploader. Every uploader gets its own registration and object
	// for a file_id; /upload/check, /upload/init and /upload/complete never return or reuse another uploader's upload.
	// true: cross-user deduplication. The first uploader that completes a file_id decides what /upload/check returns
	// to everyone else who sends that file_id. The server cannot verify that the stored bytes match the file_id, so
	// anyone who has a file can store other bytes under its id first, and later senders then hand out that content
	// (undecryptable or replaced media). Turn it on only when every uploader is trusted. See README.
	CrossUserDedup bool
	// Only with CrossUserDedup: true makes /upload/check and /upload/complete return the s3_key / path of a completed
	// shared upload only to its uploader. Other users then learn that it exists but upload their own copy (they are
	// never refused). Has no effect without CrossUserDedup (nobody gets another uploader's path then).
	CheckOwnerOnly bool
}

type Remote struct {
	Mode                string
	FileInfoEndpoint    string
	FileInfoQueryKey    string
	RemoteAwsS3BucketNm string
	// RemoteAwsS3Region is the region of the S3 bucket in api mode. Empty = the AWS SDK's standard resolution
	// (AWS_REGION / AWS_DEFAULT_REGION / shared config); start-up fails when no region can be resolved.
	RemoteAwsS3Region string
}

func init() {
	viper.SetConfigName("env")
	viper.SetConfigType("toml")
	viper.AddConfigPath(".")
}

// fatalf ends start-up with one FATAL line (tests replace it to observe the failure).
var fatalf = log.Fatalf

func NewEnv() Env {
	if err := viper.ReadInConfig(); err != nil {
		fatalf("cannot read env.toml: %s", log.SafeErr(err))
	}
	if err := viper.Unmarshal(&EnvConfig); err != nil {
		fatalf("cannot decode env.toml: %s", log.SafeErr(err))
	}
	level, format := EnvConfig.Basic.LogSettings()
	if err := log.InitLogger(level, format); err != nil {
		log.Warnf("logger: %v", err)
	}
	// Anyone who knows the signing key can forge v1 download links: refuse to start with an unusable one
	if err := ValidateSigningKey(EnvConfig.Basic.SigningKey); err != nil {
		fatalf("invalid Basic.SigningKey: %v", err)
	}
	log.Infof("configuration loaded: env=%s, httpAddress=%s, logLevel=%s, logFormat=%s, remoteMode=%s",
		EnvConfig.Basic.Env, EnvConfig.Basic.HttpAddress, level, format, EnvConfig.Remote.Mode)
	return EnvConfig
}

// LogSettings returns the log level (LOG_LEVEL from the environment, else Basic.LogLevel, else "info") and the log
// format ("console" when Env is "debug", "json" otherwise).
func (b *Basic) LogSettings() (level, format string) {
	level = strings.TrimSpace(os.Getenv("LOG_LEVEL"))
	if level == "" {
		level = strings.TrimSpace(b.LogLevel)
	}
	if level == "" {
		level = "info"
	}
	format = log.FormatJSON
	if b.IsDebug() {
		format = log.FormatConsole
	}
	return level, format
}

// MinSigningKeyLength is the minimum length of Basic.SigningKey (openssl rand -hex 32 gives 64 characters).
const MinSigningKeyLength = 32

// ValidateSigningKey checks that the v1 download-link signing key is set, is not a sample placeholder ("<...>") and
// has at least MinSigningKeyLength characters. The error never contains the key.
func ValidateSigningKey(key string) error {
	k := strings.TrimSpace(key)
	switch {
	case k == "":
		return errors.New("the signing key is empty")
	case strings.HasPrefix(k, "<") || strings.HasSuffix(k, ">"):
		return errors.New("the signing key is still a placeholder; generate one, e.g. with openssl rand -hex 32")
	case len(k) < MinSigningKeyLength:
		return fmt.Errorf("the signing key must have at least %d characters, e.g. from openssl rand -hex 32", MinSigningKeyLength)
	}
	return nil
}

func (r Remote) IsAPIMode() bool {
	return strings.EqualFold(r.Mode, "api")
}

func (r Remote) ShouldUseDatabase() bool {
	return !r.IsAPIMode()
}

func (r Remote) QueryKey() string {
	if r.FileInfoQueryKey != "" {
		return r.FileInfoQueryKey
	}
	return "fileHash"
}
