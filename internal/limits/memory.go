package limits

import (
	"context"
	"sync"
	"time"
)

// MemoryRateLimiter is a fixed-window limiter for a single gateway instance.
type MemoryRateLimiter struct {
	mu      sync.Mutex
	windows map[string]window
	now     func() time.Time
}

type window struct {
	start time.Time
	count int
}

// NewMemoryRateLimiter returns a MemoryRateLimiter.
func NewMemoryRateLimiter() *MemoryRateLimiter {
	return &MemoryRateLimiter{windows: map[string]window{}, now: time.Now}
}

// Allow implements RateLimiter.
func (l *MemoryRateLimiter) Allow(_ context.Context, keyID string, perMinute int) (Decision, error) {
	now := l.now()
	start := now.Truncate(time.Minute)

	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.windows[keyID]
	if !w.start.Equal(start) {
		w = window{start: start}
	}
	w.count++
	l.windows[keyID] = w

	if w.count > perMinute {
		return Decision{RetryAfter: start.Add(time.Minute).Sub(now)}, nil
	}
	return Decision{Allowed: true, Remaining: perMinute - w.count}, nil
}

// MemoryBudget keeps monthly spend counters for a single gateway instance.
type MemoryBudget struct {
	source SpendSource
	now    func() time.Time

	mu    sync.Mutex
	spent map[string]int64 // by keyID + month
}

// NewMemoryBudget returns a MemoryBudget backed by source.
func NewMemoryBudget(source SpendSource) *MemoryBudget {
	return &MemoryBudget{source: source, now: time.Now, spent: map[string]int64{}}
}

// Spent implements Budget.
func (b *MemoryBudget) Spent(ctx context.Context, keyID string) (int64, error) {
	now := b.now()
	k := keyID + "|" + monthKey(now)

	b.mu.Lock()
	v, ok := b.spent[k]
	b.mu.Unlock()
	if ok {
		return v, nil
	}

	v, err := b.source(ctx, keyID, monthStart(now))
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur, ok := b.spent[k]; ok { // someone initialised it meanwhile
		return cur, nil
	}
	b.spent[k] = v
	return v, nil
}

// Add implements Budget. A counter that was never read is left alone: the
// next Spent call loads the full total from the source anyway.
func (b *MemoryBudget) Add(_ context.Context, keyID string, micros int64) error {
	k := keyID + "|" + monthKey(b.now())
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.spent[k]; ok {
		b.spent[k] += micros
	}
	return nil
}
