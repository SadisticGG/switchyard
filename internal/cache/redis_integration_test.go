//go:build integration

package cache

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/testcontainers/testcontainers-go"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/redisbatch"
)

// Run with: go test -tags=integration ./...  (requires Docker)
func TestRedisExact(t *testing.T) {
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, "redis:7-alpine")
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	uri, _ := ctr.ConnectionString(ctx)
	opts, _ := redis.ParseURL(uri)
	client := redis.NewClient(opts)
	defer client.Close()
	batch := redisbatch.New(client, redisbatch.Options{})
	t.Cleanup(batch.Close)
	s := NewRedisExact(batch)

	if e, err := s.Get(ctx, "k"); err != nil || e != nil {
		t.Fatalf("miss = %v, %v", e, err)
	}
	want := &Entry{Body: json.RawMessage(`{"id":"x"}`), Provider: "p", Model: "m",
		Usage: &api.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}, CostMicros: 9}
	if err := s.Set(ctx, "k", want, time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "k")
	if err != nil || string(got.Body) != `{"id":"x"}` || got.CostMicros != 9 || got.Usage.TotalTokens != 3 {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if ttl := client.TTL(ctx, "sy:cache:k").Val(); ttl <= 0 || ttl > time.Minute {
		t.Errorf("ttl = %v", ttl)
	}
}
