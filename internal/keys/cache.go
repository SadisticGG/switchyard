package keys

import (
	"context"
	"sync"
	"time"
)

// Cache sits in front of a Store so that authenticating a request does not
// hit the database every time.
//
// Trade-off: with several gateway instances, a key revoked on one instance
// keeps working on the others for up to TTL. Revocations on this instance
// take effect immediately via Invalidate.
type Cache struct {
	store Store
	ttl   time.Duration
	now   func() time.Time

	mu      sync.Mutex
	entries map[string]cacheEntry // by hash
}

type cacheEntry struct {
	key     *Key
	expires time.Time
}

// NewCache returns a Cache with the given TTL.
func NewCache(store Store, ttl time.Duration) *Cache {
	return &Cache{store: store, ttl: ttl, now: time.Now, entries: map[string]cacheEntry{}}
}

// Lookup finds the key for a secret. Unknown secrets are not cached, so the
// cache only ever holds real keys and cannot be grown by guessing.
func (c *Cache) Lookup(ctx context.Context, secret string) (*Key, error) {
	hash := Hash(secret)
	id := string(hash)

	c.mu.Lock()
	e, ok := c.entries[id]
	c.mu.Unlock()
	if ok && c.now().Before(e.expires) {
		return e.key, nil
	}

	k, err := c.store.KeyByHash(ctx, hash)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.entries[id] = cacheEntry{key: k, expires: c.now().Add(c.ttl)}
	c.mu.Unlock()
	return k, nil
}

// Invalidate drops all cached keys.
func (c *Cache) Invalidate() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}
