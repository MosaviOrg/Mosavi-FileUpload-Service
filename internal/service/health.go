package service

import (
	"fmt"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
)

// healthErrLog limits the ERROR lines of failed health checks to one per minute.
var healthErrLog = log.NewLimiter(time.Minute)

type Health struct {
	redisClient  *infra.Redis
	postDataBase *infra.MossDBClient
}

func NewHealth(redis *infra.Redis, db *infra.MossDBClient) *Health {
	return &Health{redisClient: redis, postDataBase: db}
}

func (s *Health) HealthCheck(ctx *apicontext.ApiContext) (string, error) {
	ctx.Trace()

	var dbStatus, redisStatus string

	// Check the database connection
	if s.postDataBase == nil {
		dbStatus = "Database check skipped (remote API mode)"
	} else {
		if err := infra.CheckDatabaseConnection(s.postDataBase); err != nil {
			dbStatus = "Database connection failed: " + err.Error()
			// Probes repeat every few seconds during an outage: one ERROR per minute, the rest at DEBUG.
			healthErrLog.Errorf("[Health] database check failed: %s", log.SafeErr(err))
			return dbStatus, xerror.HealthCheckDbFailure
		} else {
			dbStatus = "Database is connected"
		}
	}

	// Check the Redis connection
	if err := s.redisClient.CheckRedisConnection(); err != nil {
		redisStatus = "Redis connection failed: " + err.Error()
		healthErrLog.Errorf("[Health] Redis check failed: %s", log.SafeErr(err))
		return redisStatus, xerror.HealthCheckRedisFailure
	} else {
		redisStatus = "Redis is connected"
	}

	var checkResult = fmt.Sprintf("Database Status: %s, Redis Status: %s", dbStatus, redisStatus)

	return checkResult, nil
}
