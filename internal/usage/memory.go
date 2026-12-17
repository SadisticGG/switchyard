package usage

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// MemoryStore keeps events in memory, for development and tests.
type MemoryStore struct {
	mu     sync.RWMutex
	events []Event
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// WriteEvents implements Store.
func (s *MemoryStore) WriteEvents(_ context.Context, events []Event) error {
	s.mu.Lock()
	s.events = append(s.events, events...)
	s.mu.Unlock()
	return nil
}

// Summary implements Store.
func (s *MemoryStore) Summary(_ context.Context, keyID string, since time.Time) (Summary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sum Summary
	for _, e := range s.events {
		if e.KeyID != keyID || e.CreatedAt.Before(since) {
			continue
		}
		sum.Requests++
		sum.PromptTokens += int64(e.PromptTokens)
		sum.CompletionTokens += int64(e.CompletionTokens)
		sum.CostMicros += e.CostMicros
		sum.SavedMicros += e.SavedMicros
		if e.Cache != "" {
			sum.CacheHits++
		}
	}
	return sum, nil
}

// All returns a copy of all stored events.
func (s *MemoryStore) All() []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.events)
}

// totalsBuilder accumulates Totals, holding latencies for the percentiles.
type totalsBuilder struct {
	t         Totals
	latencies []float64
}

func (b *totalsBuilder) add(e *Event) {
	b.t.Requests++
	if e.Status >= 400 {
		b.t.Errors++
	}
	if e.Cache != "" {
		b.t.CacheHits++
	} else {
		b.latencies = append(b.latencies, float64(e.Latency.Milliseconds()))
	}
	b.t.PromptTokens += int64(e.PromptTokens)
	b.t.CompletionTokens += int64(e.CompletionTokens)
	b.t.CostMicros += e.CostMicros
	b.t.SavedMicros += e.SavedMicros
}

func (b *totalsBuilder) totals() Totals {
	slices.Sort(b.latencies)
	t := b.t
	t.LatencyP50Ms = percentile(b.latencies, 0.5)
	t.LatencyP95Ms = percentile(b.latencies, 0.95)
	return t
}

// percentile interpolates linearly between the closest ranks, like
// PostgreSQL's percentile_cont, so both stores report the same numbers.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	pos := p * float64(len(sorted)-1)
	lo := int(pos)
	if lo+1 >= len(sorted) {
		return sorted[lo]
	}
	return sorted[lo] + (pos-float64(lo))*(sorted[lo+1]-sorted[lo])
}

// Total implements Reporter.
func (s *MemoryStore) Total(_ context.Context, q Query) (Totals, error) {
	if err := q.Validate(); err != nil {
		return Totals{}, err
	}
	var b totalsBuilder
	s.mu.RLock()
	for i := range s.events {
		if q.matches(&s.events[i]) {
			b.add(&s.events[i])
		}
	}
	s.mu.RUnlock()
	return b.totals(), nil
}

// Series implements Reporter.
func (s *MemoryStore) Series(_ context.Context, q Query, step time.Duration) ([]Bucket, error) {
	if err := errors.Join(q.Validate(), q.ValidateStep(step)); err != nil {
		return nil, err
	}
	n := int((q.Until.Sub(q.Since) + step - 1) / step)
	builders := make([]totalsBuilder, n)
	s.mu.RLock()
	for i := range s.events {
		e := &s.events[i]
		if q.matches(e) {
			builders[int(e.CreatedAt.Sub(q.Since)/step)].add(e)
		}
	}
	s.mu.RUnlock()
	out := make([]Bucket, n)
	for i := range builders {
		out[i] = Bucket{Start: q.Since.Add(time.Duration(i) * step).UTC(), Totals: builders[i].totals()}
	}
	return out, nil
}

// Breakdown implements Reporter.
func (s *MemoryStore) Breakdown(_ context.Context, q Query, by Dimension) ([]Group, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if !by.Valid() {
		return nil, errors.Join(ErrBadQuery, errors.New("by must be key, model or provider"))
	}
	groups := map[string]*totalsBuilder{}
	s.mu.RLock()
	for i := range s.events {
		e := &s.events[i]
		if !q.matches(e) {
			continue
		}
		k := map[Dimension]string{ByKey: e.KeyID, ByModel: e.Model, ByProvider: e.Provider}[by]
		if groups[k] == nil {
			groups[k] = &totalsBuilder{}
		}
		groups[k].add(e)
	}
	s.mu.RUnlock()
	out := make([]Group, 0, len(groups))
	for k, b := range groups {
		out = append(out, Group{Key: k, Totals: b.totals()})
	}
	sortGroups(out)
	return out, nil
}

// sortGroups orders by spend, then requests, then key, like the SQL store.
func sortGroups(gs []Group) {
	slices.SortFunc(gs, func(a, b Group) int {
		switch {
		case a.CostMicros != b.CostMicros:
			return cmp.Compare(b.CostMicros, a.CostMicros)
		case a.Requests != b.Requests:
			return cmp.Compare(b.Requests, a.Requests)
		default:
			return cmp.Compare(a.Key, b.Key)
		}
	})
}

// Events implements Reporter. IDs are positions in the store, starting at 1.
func (s *MemoryStore) Events(_ context.Context, q Query, before int64, limit int) ([]Record, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	limit = min(max(limit, 1), MaxEvents)
	s.mu.RLock()
	defer s.mu.RUnlock()
	start := len(s.events)
	if before > 0 {
		start = min(int(before)-1, start)
	}
	var out []Record
	for i := start - 1; i >= 0 && len(out) < limit; i-- {
		if q.matches(&s.events[i]) {
			out = append(out, Record{ID: int64(i + 1), Event: s.events[i]})
		}
	}
	return out, nil
}
