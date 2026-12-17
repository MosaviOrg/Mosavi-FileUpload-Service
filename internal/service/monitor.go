package service

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
)

// procStatOnce / procMeminfoOnce make a missing /proc file a single WARN line instead of one line per request.
var procStatOnce, procMeminfoOnce sync.Once

type MonitorService struct {
	redisClient  *infra.Redis
	postDataBase *infra.MossDBClient
}

type SystemStats struct {
	CPUUsage  float64 `json:"cpu_usage"`
	MemUsage  float64 `json:"memory_usage"`
	MemTotal  float64 `json:"memory_total"`
	MemFree   float64 `json:"memory_free"`
	Timestamp int64   `json:"timestamp"`
}

func NewMonitorService(redis *infra.Redis, db *infra.MossDBClient) *MonitorService {
	return &MonitorService{redisClient: redis, postDataBase: db}
}

func (s *MonitorService) MonitorSystem(ctx *apicontext.ApiContext) (SystemStats, error) {
	ctx.Trace()

	cpuUsage := s.getCPUUsage()
	memUsage, memTotal, memFree := s.getMemoryUsage()

	stats := SystemStats{
		CPUUsage:  cpuUsage,
		MemUsage:  memUsage,
		MemTotal:  memTotal,
		MemFree:   memFree,
		Timestamp: time.Now().Unix(),
	}

	return stats, nil
}

// getCPUUsage reads `/proc/stat` to get the CPU usage
func (s *MonitorService) getCPUUsage() float64 {
	file, err := os.ReadFile("/proc/stat")
	if err != nil {
		// Not available on this host (not Linux): said once, then the endpoint answers 0.
		procStatOnce.Do(func() { log.Warnf("[Monitor] cannot read /proc/stat, CPU usage is reported as 0: %v", err) })
		return 0
	}

	lines := strings.Split(string(file), "\n")
	if len(lines) < 1 {
		return 0
	}

	fields := strings.Fields(lines[0])[1:] // drop the "cpu" column
	if len(fields) < 4 {
		return 0
	}

	var total, idle float64
	for i, val := range fields {
		num, err := strconv.ParseFloat(val, 64)
		if err != nil {
			continue
		}
		total += num
		if i == 3 { // idle time
			idle = num
		}
	}

	return 100.0 * (1 - (idle / total)) // compute the CPU usage
}

// getMemoryUsage reads `/proc/meminfo` to get the memory usage
func (s *MonitorService) getMemoryUsage() (float64, float64, float64) {
	file, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		procMeminfoOnce.Do(func() { log.Warnf("[Monitor] cannot read /proc/meminfo, memory usage is reported as 0: %v", err) })
		return 0, 0, 0
	}

	lines := strings.Split(string(file), "\n")
	var total, free, available float64
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		key := fields[0][:len(fields[0])-1]
		value, _ := strconv.ParseFloat(fields[1], 64)

		switch key {
		case "MemTotal":
			total = value / 1024 // KB -> MB
		case "MemFree":
			free = value / 1024
		case "MemAvailable":
			available = value / 1024
		}
	}

	used := total - available
	return used, total, free
}
