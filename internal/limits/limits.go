// Package limits enforces per-key rate limits and monthly budgets.
package limits

import (
	"context"
	"time"
)

// Decision is the result of a rate-limit check.
type Decision struct {
	Allowed    bool
	Remaining  int
	RetryAfter time.Duration // set when not allowed
}

// RateLimiter limits requests per key per minute.
type RateLimiter interface {
	Allow(ctx context.Context, keyID string, perMinute int) (Decision, error)
}

// Budget tracks how much a key spent in the current month.
//
// Budgets are soft limits: the check happens before a request and the cost
// is only known after it, so a key can overshoot by its in-flight requests.
type Budget interface {
	// Spent returns the key's spend this month in micro-USD.
	Spent(ctx context.Context, keyID string) (int64, error)
	// Add adds a completed request's cost.
	Add(ctx context.Context, keyID string, micros int64) error
}

// SpendSource returns a key's spend since a time from durable storage.
// Budgets use it to initialise counters after a restart or cache miss.
type SpendSource func(ctx context.Context, keyID string, since time.Time) (int64, error)

func monthKey(t time.Time) string { return t.UTC().Format("2006-01") }

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}
