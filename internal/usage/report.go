package usage

import (
	"context"
	"errors"
	"time"
)

// Query selects usage events for reports. Since and Until are required;
// the empty string leaves a filter off.
type Query struct {
	Since, Until time.Time
	KeyID        string
	Model        string // the alias the client asked for
	Provider     string
	Cache        CacheFilter
	OnlyErrors   bool // status >= 400
}

// CacheFilter selects requests by how they were served.
type CacheFilter string

// Cache filters.
const (
	CacheAny  CacheFilter = ""
	CacheHit  CacheFilter = "hit"  // served from the cache
	CacheMiss CacheFilter = "miss" // served by a provider
)

// Dimension is what a breakdown groups by.
type Dimension string

// Breakdown dimensions.
const (
	ByKey      Dimension = "key"
	ByModel    Dimension = "model"
	ByProvider Dimension = "provider"
)

// ErrBadQuery is returned for an invalid report query.
var ErrBadQuery = errors.New("invalid report query")

// Totals aggregates events. Latency percentiles only count requests a
// provider served: cache hits take a millisecond and would hide the
// upstream latency users actually feel on a miss.
type Totals struct {
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	CacheHits        int64   `json:"cache_hits"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostMicros       int64   `json:"-"`
	SavedMicros      int64   `json:"-"`
	LatencyP50Ms     float64 `json:"latency_p50_ms"`
	LatencyP95Ms     float64 `json:"latency_p95_ms"`
}

// Bucket is one time step of a series.
type Bucket struct {
	Start time.Time `json:"start"`
	Totals
}

// Group is one row of a breakdown.
type Group struct {
	Key string `json:"key"`
	Totals
}

// Record is a stored event with its ID, for the request log.
type Record struct {
	ID int64
	Event
}

// Reporter answers the admin UI's questions about usage.
// Stores that can report implement it alongside Store.
type Reporter interface {
	// Total aggregates all matching events.
	Total(ctx context.Context, q Query) (Totals, error)
	// Series buckets matching events by step, starting at q.Since. Empty
	// buckets are included, so a chart's time axis has no gaps.
	Series(ctx context.Context, q Query, step time.Duration) ([]Bucket, error)
	// Breakdown groups matching events by a dimension, largest spend first.
	Breakdown(ctx context.Context, q Query, by Dimension) ([]Group, error)
	// Events returns matching events newest first, with IDs below before
	// (0 for the newest), at most limit of them.
	Events(ctx context.Context, q Query, before int64, limit int) ([]Record, error)
}

// Limits on report queries keep a single admin page from scanning months
// of events or drawing a chart with more points than pixels.
const (
	MaxRange   = 93 * 24 * time.Hour
	MaxBuckets = 1000
	MaxEvents  = 500
)

// Validate checks a query's time range.
func (q Query) Validate() error {
	switch {
	case q.Since.IsZero() || q.Until.IsZero():
		return errors.Join(ErrBadQuery, errors.New("since and until are required"))
	case !q.Since.Before(q.Until):
		return errors.Join(ErrBadQuery, errors.New("since must be before until"))
	case q.Until.Sub(q.Since) > MaxRange:
		return errors.Join(ErrBadQuery, errors.New("range must be at most 93 days"))
	}
	switch q.Cache {
	case CacheAny, CacheHit, CacheMiss:
	default:
		return errors.Join(ErrBadQuery, errors.New(`cache must be "hit" or "miss"`))
	}
	return nil
}

// ValidateStep checks that a series has between 1 and MaxBuckets buckets.
func (q Query) ValidateStep(step time.Duration) error {
	if step < time.Minute {
		return errors.Join(ErrBadQuery, errors.New("step must be at least 1m"))
	}
	if q.Until.Sub(q.Since)/step > MaxBuckets {
		return errors.Join(ErrBadQuery, errors.New("too many buckets: use a larger step"))
	}
	return nil
}

// Valid reports whether d is a known dimension.
func (d Dimension) Valid() bool { return d == ByKey || d == ByModel || d == ByProvider }

// matches reports whether e passes the query's filters.
func (q Query) matches(e *Event) bool {
	switch {
	case e.CreatedAt.Before(q.Since) || !e.CreatedAt.Before(q.Until):
		return false
	case q.KeyID != "" && e.KeyID != q.KeyID,
		q.Model != "" && e.Model != q.Model,
		q.Provider != "" && e.Provider != q.Provider,
		q.OnlyErrors && e.Status < 400,
		q.Cache == CacheHit && e.Cache == "",
		q.Cache == CacheMiss && e.Cache != "":
		return false
	}
	return true
}
