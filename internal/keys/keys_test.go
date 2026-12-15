package keys

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGenerate(t *testing.T) {
	s1, h1, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	s2, _, _ := Generate()
	if s1 == s2 {
		t.Error("two generated secrets are equal")
	}
	if !strings.HasPrefix(s1, SecretPrefix) || len(s1) != len(SecretPrefix)+32 {
		t.Errorf("secret = %q", s1)
	}
	if !bytes.Equal(h1, Hash(s1)) || len(h1) != 32 {
		t.Error("hash mismatch")
	}
	if p := DisplayPrefix(s1); p != s1[:10] {
		t.Errorf("prefix = %q", p)
	}
}

func TestAllows(t *testing.T) {
	open := Key{}
	limited := Key{AllowedModels: []string{"fast"}}
	if !open.Allows("anything") || !limited.Allows("fast") || limited.Allows("smart") {
		t.Error("Allows returned the wrong answer")
	}
}

func TestMemoryStore(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	budget := int64(5)
	k := &Key{ID: "key_1", Name: "a", Hash: Hash("secret"), MonthlyBudgetMicros: &budget, CreatedAt: time.Now()}
	if err := s.CreateKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateKey(ctx, k); err == nil {
		t.Error("duplicate id accepted")
	}

	budget = 99 // stored copy must not change
	got, err := s.KeyByHash(ctx, Hash("secret"))
	if err != nil || *got.MonthlyBudgetMicros != 5 {
		t.Fatalf("KeyByHash = %+v, %v", got, err)
	}
	if _, err := s.KeyByHash(ctx, Hash("other")); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown hash: %v", err)
	}

	first := time.Unix(100, 0)
	if err := s.RevokeKey(ctx, "key_1", first); err != nil {
		t.Fatal(err)
	}
	_ = s.RevokeKey(ctx, "key_1", time.Unix(200, 0))
	got, _ = s.GetKey(ctx, "key_1")
	if got.Active() || !got.RevokedAt.Equal(first) {
		t.Errorf("revoked_at = %v, want first revocation", got.RevokedAt)
	}
	if err := s.RevokeKey(ctx, "nope", first); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke unknown: %v", err)
	}
}

type countingStore struct {
	*MemoryStore
	lookups int
}

func (c *countingStore) KeyByHash(ctx context.Context, h []byte) (*Key, error) {
	c.lookups++
	return c.MemoryStore.KeyByHash(ctx, h)
}

func TestCache(t *testing.T) {
	ctx := context.Background()
	store := &countingStore{MemoryStore: NewMemoryStore()}
	_ = store.CreateKey(ctx, &Key{ID: "key_1", Hash: Hash("s")})

	now := time.Unix(0, 0)
	c := NewCache(store, time.Minute)
	c.now = func() time.Time { return now }

	for range 3 {
		if _, err := c.Lookup(ctx, "s"); err != nil {
			t.Fatal(err)
		}
	}
	if store.lookups != 1 {
		t.Errorf("lookups = %d, want 1 (cached)", store.lookups)
	}

	now = now.Add(2 * time.Minute)
	_, _ = c.Lookup(ctx, "s")
	if store.lookups != 2 {
		t.Errorf("lookups = %d, want 2 after TTL", store.lookups)
	}

	c.Invalidate()
	_, _ = c.Lookup(ctx, "s")
	if store.lookups != 3 {
		t.Errorf("lookups = %d, want 3 after Invalidate", store.lookups)
	}

	for range 2 {
		if _, err := c.Lookup(ctx, "unknown"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if store.lookups != 5 {
		t.Errorf("unknown keys must not be cached, lookups = %d", store.lookups)
	}
}
