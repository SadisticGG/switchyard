package limits

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/SadisticGG/switchyard/internal/redisbatch"
)

// RedisRateLimiter is a fixed-window limiter shared by all gateway instances.
// The increment and the expiry are set atomically in one Lua script.
// Commands go through a redisbatch.Doer, so concurrent requests share
// pipelines. Scripts are sent with EVAL, which works inside a pipeline;
// Redis caches the compiled script by its hash.
type RedisRateLimiter struct {
	redis redisbatch.Doer
	now   func() time.Time
}

// NewRedisRateLimiter returns a RedisRateLimiter.
func NewRedisRateLimiter(r redisbatch.Doer) *RedisRateLimiter {
	return &RedisRateLimiter{redis: r, now: time.Now}
}

const rateScript = `
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return n
`

// Allow implements RateLimiter.
func (l *RedisRateLimiter) Allow(ctx context.Context, keyID string, perMinute int) (Decision, error) {
	now := l.now()
	start := now.Truncate(time.Minute)
	key := fmt.Sprintf("sy:rl:%s:%d", keyID, start.Unix())
	// The key only has to outlive its window; two minutes covers clock skew.
	var cmd *redis.Cmd
	err := l.redis.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
		cmd = p.Eval(ctx, rateScript, []string{key}, (2 * time.Minute).Milliseconds())
		return cmd
	})
	if err != nil {
		return Decision{}, fmt.Errorf("rate limit: %w", err)
	}
	count, err := cmd.Int64()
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
	redis  redisbatch.Doer
	source SpendSource
	now    func() time.Time
}

// NewRedisBudget returns a RedisBudget.
func NewRedisBudget(r redisbatch.Doer, source SpendSource) *RedisBudget {
	return &RedisBudget{redis: r, source: source, now: time.Now}
}

// get reads an integer counter; redis.Nil means it does not exist.
func (b *RedisBudget) get(ctx context.Context, key string) (int64, error) {
	var cmd *redis.StringCmd
	if err := b.redis.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
		cmd = p.Get(ctx, key)
		return cmd
	}); err != nil {
		return 0, err
	}
	return cmd.Int64()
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

	v, err := b.get(ctx, key)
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
	var setnx *redis.BoolCmd
	if err := b.redis.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
		setnx = p.SetNX(ctx, key, v, spendTTL)
		return setnx
	}); err != nil {
		return 0, fmt.Errorf("budget: %w", err)
	}
	if !setnx.Val() {
		return b.get(ctx, key)
	}
	return v, nil
}

const addScript = `
if redis.call('EXISTS', KEYS[1]) == 1 then
  return redis.call('INCRBY', KEYS[1], ARGV[1])
end
return -1
`

// Add implements Budget. Like MemoryBudget, it only increments counters that
// exist; a missing counter is initialised from durable storage on next read.
func (b *RedisBudget) Add(ctx context.Context, keyID string, micros int64) error {
	key := b.key(keyID, b.now())
	if err := b.redis.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
		return p.Eval(ctx, addScript, []string{key}, micros)
	}); err != nil {
		return fmt.Errorf("budget: %w", err)
	}
	return nil
}
