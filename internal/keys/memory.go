package keys

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"
)

// MemoryStore keeps keys in memory. Keys are lost on restart: use it for
// development and tests, and PostgreSQL in production.
type MemoryStore struct {
	mu   sync.RWMutex
	byID map[string]Key
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{byID: map[string]Key{}}
}

// CreateKey implements Store.
func (s *MemoryStore) CreateKey(_ context.Context, k *Key) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[k.ID]; ok {
		return fmt.Errorf("key %s already exists", k.ID)
	}
	s.byID[k.ID] = clone(*k)
	return nil
}

// ListKeys implements Store. Keys are ordered by creation time.
func (s *MemoryStore) ListKeys(context.Context) ([]Key, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Key, 0, len(s.byID))
	for _, k := range s.byID {
		out = append(out, clone(k))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// GetKey implements Store.
func (s *MemoryStore) GetKey(_ context.Context, id string) (*Key, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	k, ok := s.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	c := clone(k)
	return &c, nil
}

// KeyByHash implements Store.
func (s *MemoryStore) KeyByHash(_ context.Context, hash []byte) (*Key, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range s.byID {
		if slices.Equal(k.Hash, hash) {
			c := clone(k)
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

// RevokeKey implements Store. Revoking twice keeps the first revocation time.
func (s *MemoryStore) RevokeKey(_ context.Context, id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.byID[id]
	if !ok {
		return ErrNotFound
	}
	if k.RevokedAt == nil {
		k.RevokedAt = &at
		s.byID[id] = k
	}
	return nil
}

// clone deep-copies a key so callers cannot mutate stored state.
func clone(k Key) Key {
	k.Hash = slices.Clone(k.Hash)
	k.AllowedModels = slices.Clone(k.AllowedModels)
	if k.MonthlyBudgetMicros != nil {
		v := *k.MonthlyBudgetMicros
		k.MonthlyBudgetMicros = &v
	}
	if k.RPMLimit != nil {
		v := *k.RPMLimit
		k.RPMLimit = &v
	}
	if k.RevokedAt != nil {
		v := *k.RevokedAt
		k.RevokedAt = &v
	}
	return k
}
