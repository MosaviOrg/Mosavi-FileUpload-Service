package downloadguard

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// MemoryStore counts in process. With several service instances each instance counts on its own, so the effective limit is about instances x threshold;
// a ban also only takes effect on the instance that recorded the miss.
type MemoryStore struct {
	mu      sync.Mutex
	now     func() time.Time
	maxKeys int
	counts  map[string]memCounter
	bans    map[string]time.Time
}

type memCounter struct {
	n       int64
	expires time.Time
}

// DefaultMemoryMaxKeys is the upper bound of counter keys. It prevents unbounded growth when an attacker rotates pubkeys: when exceeded, expired entries are purged first, and if still exceeded the counters are cleared (the let-through side).
const DefaultMemoryMaxKeys = 200000

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{now: time.Now, maxKeys: DefaultMemoryMaxKeys, counts: map[string]memCounter{}, bans: map[string]time.Time{}}
}

func (m *MemoryStore) Incr(_ context.Context, key string, window time.Duration) (int64, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	c, ok := m.counts[key]
	if !ok || !now.Before(c.expires) {
		if !ok && len(m.counts) >= m.maxKeys {
			m.sweepLocked(now)
			if len(m.counts) >= m.maxKeys {
				m.counts = map[string]memCounter{}
			}
		}
		c = memCounter{expires: now.Add(window)}
	}
	c.n++
	m.counts[key] = c
	return c.n, c.expires.Sub(now), nil
}

func (m *MemoryStore) Ban(_ context.Context, key string, d time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if len(m.bans) >= m.maxKeys {
		for k, until := range m.bans {
			if !now.Before(until) {
				delete(m.bans, k)
			}
		}
	}
	m.bans[key] = now.Add(d)
	return nil
}

func (m *MemoryStore) BannedFor(_ context.Context, key string) (time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	until, ok := m.bans[key]
	if !ok {
		return 0, nil
	}
	left := until.Sub(m.now())
	if left <= 0 {
		delete(m.bans, key)
		return 0, nil
	}
	return left, nil
}

func (m *MemoryStore) sweepLocked(now time.Time) {
	for k, c := range m.counts {
		if !now.Before(c.expires) {
			delete(m.counts, k)
		}
	}
}

// RedisStore shares counters through Redis (consistent across instances). Key prefix fus:dlguard:.
type RedisStore struct {
	c redis.UniversalClient
}

func NewRedisStore(c redis.UniversalClient) *RedisStore { return &RedisStore{c: c} }

const redisPrefix = "fus:dlguard:"

// INCR and the first expiry setting are done in one script, so that a successful INCR with a failed EXPIRE cannot leave a counter that never expires. Returns {count, remaining milliseconds}.
var incrScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return {n, redis.call('PTTL', KEYS[1])}
`)

func (r *RedisStore) Incr(ctx context.Context, key string, window time.Duration) (int64, time.Duration, error) {
	v, err := incrScript.Run(ctx, r.c, []string{redisPrefix + key}, window.Milliseconds()).Int64Slice()
	if err != nil {
		return 0, 0, err
	}
	if len(v) != 2 {
		return 0, 0, fmt.Errorf("unexpected incr result length %d", len(v))
	}
	ttl := time.Duration(v[1]) * time.Millisecond
	if ttl < 0 {
		ttl = 0
	}
	return v[0], ttl, nil
}

func (r *RedisStore) Ban(ctx context.Context, key string, d time.Duration) error {
	return r.c.Set(ctx, redisPrefix+key, "1", d).Err()
}

func (r *RedisStore) BannedFor(ctx context.Context, key string) (time.Duration, error) {
	d, err := r.c.PTTL(ctx, redisPrefix+key).Result()
	if err != nil {
		return 0, err
	}
	if d <= 0 { // -2 does not exist / -1 no expiry (should not happen)
		return 0, nil
	}
	return d, nil
}
