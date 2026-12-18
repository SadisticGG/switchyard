package limits

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisRateLimiter is a fixed-window limiter shared by all gateway instances.
// The increment and the expiry are set atomically in one Lua script.
type RedisRateLimiter struct {
	client redis.Cmdable
	now    func() time.Time
}

// NewRedisRateLimiter returns a RedisRateLimiter.
func NewRedisRateLimiter(client redis.Cmdable) *RedisRateLimiter {
	return &RedisRateLimiter{client: client, now: time.Now}
}

var rateScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return n
`)

// Allow implements RateLimiter.
func (l *RedisRateLimiter) Allow(ctx context.Context, keyID string, perMinute int) (Decision, error) {
	now := l.now()
	start := now.Truncate(time.Minute)
	key := fmt.Sprintf("sy:rl:%s:%d", keyID, start.Unix())
	// The key only has to outlive its window; two minutes covers clock skew.
	count, err := rateScript.Run(ctx, l.client, []string{key}, (2 * time.Minute).Milliseconds()).Int64()
	if err != nil {
		return Decision{}, fmt.Errorf("rate limit: %w", err)
	}
	if count > int64(perMinute) {
		return Decision{RetryAfter: start.Add(time.Minute).Sub(now)}, nil
	}
	return Decision{Allowed: true, Remaining: perMinute - int(count)}, nil
}

// RedisBudget keeps monthly spend counters in Redis, shared by all instances.
// Counters are initialised from the SpendSource on first use each month.
type RedisBudget struct {
	client redis.Cmdable
	source SpendSource
	now    func() time.Time
}

// NewRedisBudget returns a RedisBudget.
func NewRedisBudget(client redis.Cmdable, source SpendSource) *RedisBudget {
	return &RedisBudget{client: client, source: source, now: time.Now}
}

// Counters outlive their month a little so late reads still work.
const spendTTL = 40 * 24 * time.Hour

func (b *RedisBudget) key(keyID string, t time.Time) string {
	return "sy:spend:" + keyID + ":" + monthKey(t)
}

// Spent implements Budget.
func (b *RedisBudget) Spent(ctx context.Context, keyID string) (int64, error) {
	now := b.now()
	key := b.key(keyID, now)

	v, err := b.client.Get(ctx, key).Int64()
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, redis.Nil) {
		return 0, fmt.Errorf("budget: %w", err)
	}

	v, err = b.source(ctx, keyID, monthStart(now))
	if err != nil {
		return 0, err
	}
	// SETNX: if another instance initialised it first, keep theirs.
	set, err := b.client.SetNX(ctx, key, v, spendTTL).Result()
	if err != nil {
		return 0, fmt.Errorf("budget: %w", err)
	}
	if !set {
		return b.client.Get(ctx, key).Int64()
	}
	return v, nil
}

var addScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
  return redis.call('INCRBY', KEYS[1], ARGV[1])
end
return -1
`)

// Add implements Budget. Like MemoryBudget, it only increments counters that
// exist; a missing counter is initialised from durable storage on next read.
func (b *RedisBudget) Add(ctx context.Context, keyID string, micros int64) error {
	if err := addScript.Run(ctx, b.client, []string{b.key(keyID, b.now())}, micros).Err(); err != nil {
		return fmt.Errorf("budget: %w", err)
	}
	return nil
}
