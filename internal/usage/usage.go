// Package usage records per-request token usage and cost.
package usage

import (
	"context"
	"math"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/config"
)

// Event is one completed (or failed) request.
type Event struct {
	KeyID            string // empty when auth is disabled
	RequestID        string
	Model            string // what the client asked for
	Provider         string // who served it
	UpstreamModel    string
	Status           int
	PromptTokens     int
	CompletionTokens int
	CostMicros       int64 // micro-USD: 1_000_000 = $1
	Latency          time.Duration
	Streamed         bool
	CreatedAt        time.Time
	// Cache is "exact" or "semantic" when the answer came from the cache.
	// Such requests cost nothing; SavedMicros is what they would have cost.
	Cache       string
	SavedMicros int64
}

// Summary aggregates events.
type Summary struct {
	Requests         int64
	PromptTokens     int64
	CompletionTokens int64
	CostMicros       int64
	CacheHits        int64
	SavedMicros      int64
}

// Store persists events and answers aggregate queries.
type Store interface {
	WriteEvents(ctx context.Context, events []Event) error
	// Summary aggregates a key's events created at or after since.
	Summary(ctx context.Context, keyID string, since time.Time) (Summary, error)
}

// MonthStart returns the start of t's calendar month in UTC.
// Budgets reset at this boundary.
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Price is a model's price in USD per million tokens.
type Price struct {
	Input  float64
	Output float64
}

// Pricing maps "provider/upstream-model" to a price.
type Pricing map[string]Price

// NewPricing builds a Pricing table from config.
func NewPricing(prices []config.Price) Pricing {
	p := make(Pricing, len(prices))
	for _, c := range prices {
		p[c.Provider+"/"+c.Model] = Price{Input: c.Input, Output: c.Output}
	}
	return p
}

// Cost returns the cost of a request in micro-USD and whether a price was known.
//
// A price in USD per 1M tokens is numerically equal to micro-USD per token,
// so cost is a plain multiply, kept in integers to avoid float drift in sums.
func (p Pricing) Cost(provider, model string, u *api.Usage) (int64, bool) {
	price, ok := p[provider+"/"+model]
	if !ok || u == nil {
		return 0, ok
	}
	return int64(math.Round(float64(u.PromptTokens)*price.Input + float64(u.CompletionTokens)*price.Output)), true
}

// MicrosToUSD converts micro-USD to dollars for display.
func MicrosToUSD(m int64) float64 { return float64(m) / 1e6 }

// USDToMicros converts dollars to micro-USD.
func USDToMicros(usd float64) int64 { return int64(math.Round(usd * 1e6)) }
