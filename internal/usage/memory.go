package usage

import (
	"context"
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

// Events returns a copy of all stored events.
func (s *MemoryStore) Events() []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.events)
}
