package cache

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/SadisticGG/switchyard/internal/redisbatch"
)

// ExactStore maps exact keys to entries.
type ExactStore interface {
	// Get returns the entry or nil on a miss.
	Get(ctx context.Context, key string) (*Entry, error)
	Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error
}

// SemanticStore finds the closest cached prompt within a context.
// Vectors are unit length, so cosine similarity is a dot product.
type SemanticStore interface {
	// Nearest returns the closest live entry and its cosine similarity,
	// or a nil entry if the context has none.
	Nearest(ctx context.Context, contextKey string, vec []float32) (*Entry, float64, error)
	Put(ctx context.Context, contextKey, prompt string, vec []float32, e *Entry, ttl time.Duration) error
}

// RedisExact keeps entries in Redis, shared by all gateway instances.
// Expiry is Redis's job (SET ... EX); configure maxmemory-policy allkeys-lru
// or volatile-lru to bound memory.
type RedisExact struct {
	redis redisbatch.Doer
}

// NewRedisExact returns an ExactStore whose commands go through r.
func NewRedisExact(r redisbatch.Doer) *RedisExact { return &RedisExact{redis: r} }

func redisKey(key string) string { return "sy:cache:" + key }

// Get implements ExactStore.
func (s *RedisExact) Get(ctx context.Context, key string) (*Entry, error) {
	var cmd *redis.StringCmd
	err := s.redis.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
		cmd = p.Get(ctx, redisKey(key))
		return cmd
	})
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cache get: %w", err)
	}
	b, _ := cmd.Bytes()
	var e Entry
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("cache get: %w", err)
	}
	return &e, nil
}

// Set implements ExactStore.
func (s *RedisExact) Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := s.redis.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
		return p.Set(ctx, redisKey(key), b, ttl)
	}); err != nil {
		return fmt.Errorf("cache set: %w", err)
	}
	return nil
}

// MemoryExact is a size-bounded LRU with per-entry expiry, for a single
// instance or development.
type MemoryExact struct {
	mu    sync.Mutex
	max   int
	order *list.List // front = most recently used
	items map[string]*list.Element
	now   func() time.Time
}

type memItem struct {
	key     string
	entry   *Entry
	expires time.Time
}

// NewMemoryExact returns an LRU holding at most maxEntries.
func NewMemoryExact(maxEntries int) *MemoryExact {
	return &MemoryExact{max: max(maxEntries, 1), order: list.New(), items: map[string]*list.Element{}, now: time.Now}
}

// Get implements ExactStore.
func (s *MemoryExact) Get(_ context.Context, key string) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.items[key]
	if !ok {
		return nil, nil
	}
	it := el.Value.(*memItem)
	if !s.now().Before(it.expires) {
		s.order.Remove(el)
		delete(s.items, key)
		return nil, nil
	}
	s.order.MoveToFront(el)
	return it.entry, nil
}

// Set implements ExactStore.
func (s *MemoryExact) Set(_ context.Context, key string, e *Entry, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	expires := s.now().Add(ttl)
	if el, ok := s.items[key]; ok {
		it := el.Value.(*memItem)
		it.entry, it.expires = e, expires
		s.order.MoveToFront(el)
		return nil
	}
	s.items[key] = s.order.PushFront(&memItem{key: key, entry: e, expires: expires})
	for s.order.Len() > s.max {
		oldest := s.order.Back()
		s.order.Remove(oldest)
		delete(s.items, oldest.Value.(*memItem).key)
	}
	return nil
}

// Len returns the number of stored entries, expired ones included.
func (s *MemoryExact) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.order.Len()
}

// MemorySemantic is a brute-force vector store, for a single instance or
// development. Each context keeps its newest maxPerContext entries.
type MemorySemantic struct {
	mu            sync.Mutex
	maxPerContext int
	contexts      map[string][]vecItem
	now           func() time.Time
}

type vecItem struct {
	vec     []float32
	entry   *Entry
	expires time.Time
}

// NewMemorySemantic returns an empty MemorySemantic.
func NewMemorySemantic(maxPerContext int) *MemorySemantic {
	return &MemorySemantic{maxPerContext: max(maxPerContext, 1), contexts: map[string][]vecItem{}, now: time.Now}
}

// Nearest implements SemanticStore.
func (s *MemorySemantic) Nearest(_ context.Context, contextKey string, vec []float32) (*Entry, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	items := s.contexts[contextKey][:0]
	var (
		best    *Entry
		bestSim = math.Inf(-1)
	)
	for _, it := range s.contexts[contextKey] {
		if !now.Before(it.expires) {
			continue
		}
		items = append(items, it)
		if sim := Dot(it.vec, vec); sim > bestSim {
			best, bestSim = it.entry, sim
		}
	}
	s.contexts[contextKey] = items // drop expired entries in place
	if best == nil {
		return nil, 0, nil
	}
	return best, bestSim, nil
}

// Put implements SemanticStore.
func (s *MemorySemantic) Put(_ context.Context, contextKey, _ string, vec []float32, e *Entry, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.contexts[contextKey]
	items = append(items, vecItem{vec: vec, entry: e, expires: s.now().Add(ttl)})
	if len(items) > s.maxPerContext {
		items = items[len(items)-s.maxPerContext:]
	}
	s.contexts[contextKey] = items
	return nil
}

// Dot returns the dot product of two equal-length vectors.
func Dot(a, b []float32) float64 {
	var sum float64
	for i := range min(len(a), len(b)) {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
