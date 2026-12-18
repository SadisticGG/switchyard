//go:build integration

package redisbatch

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
)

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

// Many callers at once: every command runs exactly once, each caller gets its
// own result, and they share pipelines.
func TestConcurrentCallersSharePipelines(t *testing.T) {
	client := newRedis(t)
	b := New(client, Options{Workers: 2})
	defer b.Close()
	ctx := context.Background()

	const n = 2000
	var wg sync.WaitGroup
	results := make([]int64, n)
	for i := range n {
		wg.Go(func() {
			var cmd *redis.IntCmd
			if err := b.Do(ctx, func(p redis.Pipeliner) redis.Cmder {
				cmd = p.Incr(ctx, "counter")
				return cmd
			}); err != nil {
				t.Error(err)
				return
			}
			results[i] = cmd.Val()
		})
	}
	wg.Wait()

	seen := make(map[int64]bool, n)
	for _, v := range results {
		if v < 1 || v > n || seen[v] {
			t.Fatalf("result %d is out of range or repeated", v)
		}
		seen[v] = true
	}
	if got, _ := client.Get(ctx, "counter").Int64(); got != n {
		t.Errorf("counter = %d, want %d", got, n)
	}
	batches, cmds := b.Stats()
	if cmds != n || batches >= n {
		t.Errorf("%d commands in %d pipelines, want %d in fewer", cmds, batches, n)
	}
	t.Logf("%d commands in %d pipelines, %.1f per pipeline", cmds, batches, float64(cmds)/float64(batches))
}

// A command's own error, redis.Nil included, goes to its caller only.
func TestPerCommandErrors(t *testing.T) {
	client := newRedis(t)
	b := New(client, Options{})
	defer b.Close()
	ctx := context.Background()
	if err := client.Set(ctx, "text", "abc", 0).Err(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var missing, wrongType, ok error
	wg.Go(func() {
		missing = b.Do(ctx, func(p redis.Pipeliner) redis.Cmder { return p.Get(ctx, "nothing") })
	})
	wg.Go(func() {
		wrongType = b.Do(ctx, func(p redis.Pipeliner) redis.Cmder { return p.Incr(ctx, "text") })
	})
	wg.Go(func() {
		ok = b.Do(ctx, func(p redis.Pipeliner) redis.Cmder { return p.Get(ctx, "text") })
	})
	wg.Wait()
	if !errors.Is(missing, redis.Nil) {
		t.Errorf("missing key: %v, want redis.Nil", missing)
	}
	if wrongType == nil {
		t.Error("INCR on a string: no error")
	}
	if ok != nil {
		t.Errorf("GET: %v", ok)
	}
}
