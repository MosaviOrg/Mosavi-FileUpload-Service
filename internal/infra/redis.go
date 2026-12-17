package infra

import (
	"crypto/tls"
	"fmt"
	"time"

	"github.com/go-redsync/redsync/v4"
	"github.com/go-redsync/redsync/v4/redis/goredis/v9"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/redis/go-redis/v9"
	"golang.org/x/net/context"
)

type Redis struct {
	Client  redis.UniversalClient
	Redsync *redsync.Redsync
}

func init() {
	// go-redis writes its own lines (pool dial failures and so on) to stderr with the server address; send them
	// through the service logger instead, scrubbed and at most one WARN per minute.
	redis.SetLogger(redisLogger{})
}

// redisLog limits the WARN lines of go-redis to one per minute (the others at DEBUG).
var redisLog = log.NewLimiter(time.Minute)

// redisLogger adapts go-redis' internal logger to the service logger.
type redisLogger struct{}

func (redisLogger) Printf(_ context.Context, format string, v ...interface{}) {
	redisLog.Warnf("[Redis] %s", log.Scrub(fmt.Sprintf(format, v...)))
}

func NewRedis(config config.Env) *Redis {
	envRedis := config.Redis

	// Use UniversalClient to support both single-node and cluster mode
	options := &redis.UniversalOptions{
		Addrs:    []string{fmt.Sprintf("%s:%s", envRedis.Host, envRedis.Port)},
		Password: envRedis.Password,
		DB:       envRedis.DB,
	}

	// If TLS is true, add the TLS configuration
	if envRedis.TLS {
		options.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}

	client := redis.NewUniversalClient(options)

	// Create the Redsync connection pool
	pool := goredis.NewPool(client)
	rs := redsync.New(pool)

	return &Redis{Client: client, Redsync: rs}
}

// CheckRedisConnection checks the Redis connection
func (r *Redis) CheckRedisConnection() error {
	pong, err := r.Client.Ping(context.Background()).Result()
	if err != nil {
		return err
	}
	if pong != "PONG" {
		return fmt.Errorf("unexpected response from Redis: %s", pong)
	}
	return nil
}

// NewFailFastRedisClient is the Redis client dedicated to download rate limiting (same address / auth / TLS as NewRedis):
// no retries, and read/write timeouts follow the ctx deadline (ContextTimeoutEnabled), so callers can use a short timeout to fail fast and let the request through.
// The client shared with NewRedis retries 3 times by default with a 3 second read timeout, so every download would be held for seconds when Redis does not respond.
func NewFailFastRedisClient(config config.Env, timeout time.Duration) redis.UniversalClient {
	envRedis := config.Redis
	options := &redis.UniversalOptions{
		Addrs:                 []string{fmt.Sprintf("%s:%s", envRedis.Host, envRedis.Port)},
		Password:              envRedis.Password,
		DB:                    envRedis.DB,
		MaxRetries:            -1,
		DialTimeout:           timeout,
		ReadTimeout:           timeout,
		WriteTimeout:          timeout,
		PoolTimeout:           timeout,
		ContextTimeoutEnabled: true,
	}
	if envRedis.TLS {
		options.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return redis.NewUniversalClient(options)
}
