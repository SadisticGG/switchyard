//go:build integration

package limits

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/testcontainers/testcontainers-go"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/SadisticGG/switchyard/internal/redisbatch"
)

// Run with: go test -tags=integration ./...  (requires Docker)
func newRedis(t *testing.T) *redis.Client {
	t.Helper()
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, "redis:7-alpine")
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	uri, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opts, err := redis.ParseURL(uri)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestRedisRateLimiter(t *testing.T) {
	ctx := context.Background()
	l := NewRedisRateLimiter(redisbatch.Direct{Client: newRedis(t)})
	now := time.Date(2026, 12, 14, 10, 0, 45, 0, time.UTC)
	l.now = func() time.Time { return now }

	for i := range 2 {
		if d, err := l.Allow(ctx, "k", 2); err != nil || !d.Allowed {
			t.Fatalf("request %d: %+v %v", i, d, err)
		}
	}
	d, err := l.Allow(ctx, "k", 2)
	if err != nil || d.Allowed || d.RetryAfter != 15*time.Second {
		t.Errorf("3rd request: %+v %v", d, err)
	}

	now = now.Add(15 * time.Second)
	if d, _ := l.Allow(ctx, "k", 2); !d.Allowed {
		t.Error("new window must allow again")
	}
}

func TestRedisBudget(t *testing.T) {
	ctx := context.Background()
	client := newRedis(t)
	loads := 0
	source := func(context.Context, string, time.Time) (int64, error) {
		loads++
		return 1000, nil
	}
	batch := redisbatch.New(client, redisbatch.Options{})
	t.Cleanup(batch.Close)
	b1 := NewRedisBudget(batch, source)
	b2 := NewRedisBudget(redisbatch.Direct{Client: client}, source) // a second gateway instance, unbatched

	_ = b1.Add(ctx, "k", 5) // no counter yet: ignored
	if v, err := b1.Spent(ctx, "k"); err != nil || v != 1000 {
		t.Fatalf("Spent = %d, %v", v, err)
	}
	_ = b2.Add(ctx, "k", 50)
	if v, _ := b1.Spent(ctx, "k"); v != 1050 {
		t.Errorf("instances must share the counter, got %d", v)
	}
	if loads != 1 {
		t.Errorf("source loads = %d, want 1", loads)
	}
	if ttl := client.TTL(ctx, b1.key("k", time.Now())).Val(); ttl <= 0 {
		t.Errorf("counter has no expiry: %v", ttl)
	}
}
