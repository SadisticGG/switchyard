// Package usagetest is a contract test for usage.Reporter implementations:
// the in-memory store and PostgreSQL must give the admin UI the same answers.
package usagetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/usage"
)

// T0 is the start of the fixture's hour.
var T0 = time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC)

// Fixture is eight events in one hour: two keys, two models, two
// providers, one error, two cache hits. Key IDs must exist where the store
// enforces foreign keys.
func Fixture(keyA, keyB string) []usage.Event {
	ev := func(minute int, key, model, provider string, status int, cost int64, latency int, cache string, saved int64) usage.Event {
		return usage.Event{
			KeyID: key, RequestID: "req", Model: model, Provider: provider, UpstreamModel: provider + "-m",
			Status: status, PromptTokens: 10, CompletionTokens: 20, CostMicros: cost,
			Latency: time.Duration(latency) * time.Millisecond, CreatedAt: T0.Add(time.Duration(minute) * time.Minute),
			Cache: cache, SavedMicros: saved,
		}
	}
	return []usage.Event{
		ev(1, keyA, "smart", "openai", 200, 300, 100, "", 0),
		ev(2, keyA, "smart", "openai", 200, 300, 200, "", 0),
		ev(3, keyA, "smart", "cache", 200, 0, 1, "exact", 300),
		ev(16, keyB, "smart", "anthropic", 200, 500, 300, "", 0),
		ev(17, keyB, "fast", "openai", 502, 0, 400, "", 0),
		ev(31, keyB, "fast", "openai", 200, 100, 500, "", 0),
		ev(32, keyA, "fast", "cache", 200, 0, 2, "semantic", 100),
		ev(59, keyA, "smart", "anthropic", 200, 500, 600, "", 0),
	}
}

// Run checks r against the fixture, which write must have stored.
func Run(t *testing.T, r usage.Reporter, keyA, keyB string) {
	t.Helper()
	ctx := context.Background()
	hour := usage.Query{Since: T0, Until: T0.Add(time.Hour)}

	t.Run("total", func(t *testing.T) {
		got, err := r.Total(ctx, hour)
		if err != nil {
			t.Fatal(err)
		}
		// Latency over the six provider-served requests: 100..600ms.
		if got.Requests != 8 || got.Errors != 1 || got.CacheHits != 2 || got.CostMicros != 1700 ||
			got.SavedMicros != 400 || got.PromptTokens != 80 || got.LatencyP50Ms != 350 || got.LatencyP95Ms != 575 {
			t.Errorf("total = %+v", got)
		}
		none, err := r.Total(ctx, usage.Query{Since: hour.Since, Until: hour.Until, KeyID: "nobody"})
		if err != nil || none != (usage.Totals{}) {
			t.Errorf("no events = %+v, %v", none, err)
		}
	})

	t.Run("series", func(t *testing.T) {
		got, err := r.Series(ctx, hour, 15*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 {
			t.Fatalf("buckets = %d, want 4", len(got))
		}
		want := []struct {
			requests, errors, hits int64
			cost                   int64
			p50                    float64
		}{
			{3, 0, 1, 600, 150}, // cache hit left out of latency
			{2, 1, 0, 500, 350}, // 300 and 400
			{2, 0, 1, 100, 500}, // only the 500ms miss
			{1, 0, 0, 500, 600},
		}
		for i, w := range want {
			b := got[i]
			if !b.Start.Equal(T0.Add(time.Duration(i)*15*time.Minute)) || b.Requests != w.requests ||
				b.Errors != w.errors || b.CacheHits != w.hits || b.CostMicros != w.cost || b.LatencyP50Ms != w.p50 {
				t.Errorf("bucket %d = %+v, want %+v", i, b, w)
			}
		}
		empty, err := r.Series(ctx, usage.Query{Since: T0.Add(-time.Hour), Until: T0}, 30*time.Minute)
		if err != nil || len(empty) != 2 || empty[0].Requests != 0 {
			t.Errorf("empty range = %+v, %v", empty, err)
		}
	})

	t.Run("breakdown", func(t *testing.T) {
		got, err := r.Breakdown(ctx, hour, usage.ByProvider)
		if err != nil {
			t.Fatal(err)
		}
		order := ""
		for _, g := range got {
			order += g.Key + ","
		}
		if order != "anthropic,openai,cache," {
			t.Fatalf("order = %s, want by spend", order)
		}
		if a := got[0]; a.Requests != 2 || a.CostMicros != 1000 || a.LatencyP50Ms != 450 || a.LatencyP95Ms != 585 {
			t.Errorf("anthropic = %+v", a)
		}
		if c := got[2]; c.CacheHits != 2 || c.SavedMicros != 400 || c.LatencyP50Ms != 0 {
			t.Errorf("cache = %+v", c)
		}

		byKey, err := r.Breakdown(ctx, usage.Query{Since: hour.Since, Until: hour.Until, Model: "smart"}, usage.ByKey)
		if err != nil || len(byKey) != 2 || byKey[0].Key != keyA || byKey[0].Requests != 4 || byKey[1].CostMicros != 500 {
			t.Errorf("by key for smart = %+v, %v", byKey, err)
		}
		if _, err := r.Breakdown(ctx, hour, "colour"); !errors.Is(err, usage.ErrBadQuery) {
			t.Errorf("bad dimension: %v", err)
		}
	})

	t.Run("events", func(t *testing.T) {
		page, err := r.Events(ctx, hour, 0, 3)
		if err != nil || len(page) != 3 {
			t.Fatalf("first page = %d, %v", len(page), err)
		}
		if !page[0].CreatedAt.Equal(T0.Add(59*time.Minute)) || page[0].Latency != 600*time.Millisecond || page[0].KeyID != keyA {
			t.Errorf("newest = %+v", page[0])
		}
		rest, err := r.Events(ctx, hour, page[2].ID, 100)
		if err != nil || len(rest) != 5 || rest[0].ID >= page[2].ID {
			t.Fatalf("next page = %d, %v", len(rest), err)
		}

		errs, _ := r.Events(ctx, usage.Query{Since: hour.Since, Until: hour.Until, OnlyErrors: true}, 0, 10)
		hits, _ := r.Events(ctx, usage.Query{Since: hour.Since, Until: hour.Until, Cache: usage.CacheHit}, 0, 10)
		keyB, _ := r.Events(ctx, usage.Query{Since: hour.Since, Until: hour.Until, KeyID: keyB, Provider: "openai"}, 0, 10)
		if len(errs) != 1 || errs[0].Status != 502 || len(hits) != 2 || hits[0].Cache != "semantic" || len(keyB) != 2 {
			t.Errorf("filters: errors %d, hits %d, key b on openai %d", len(errs), len(hits), len(keyB))
		}
	})

	t.Run("validation", func(t *testing.T) {
		for _, q := range []usage.Query{
			{},
			{Since: T0, Until: T0},
			{Since: T0, Until: T0.Add(100 * 24 * time.Hour)},
			{Since: T0, Until: T0.Add(time.Hour), Cache: "maybe"},
		} {
			if _, err := r.Events(ctx, q, 0, 1); !errors.Is(err, usage.ErrBadQuery) {
				t.Errorf("Events(%+v) err = %v", q, err)
			}
		}
		if _, err := r.Series(ctx, hour, time.Second); !errors.Is(err, usage.ErrBadQuery) {
			t.Errorf("1s step: %v", err)
		}
		if _, err := r.Series(ctx, usage.Query{Since: T0, Until: T0.Add(48 * time.Hour)}, time.Minute); !errors.Is(err, usage.ErrBadQuery) {
			t.Errorf("2880 buckets: %v", err)
		}
	})
}
