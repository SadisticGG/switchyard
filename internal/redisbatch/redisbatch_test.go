package redisbatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// A server that refuses connections: every command fails, and every caller
// gets that failure rather than hanging.
func TestErrorsReachEveryCaller(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: time.Second})
	defer func() { _ = client.Close() }()
	b := New(client, Options{Workers: 1})
	defer b.Close()

	errs := make(chan error, 20)
	for range 20 {
		go func() {
			errs <- b.Do(context.Background(), func(p redis.Pipeliner) redis.Cmder { return p.Get(context.Background(), "k") })
		}()
	}
	for range 20 {
		if err := <-errs; err == nil || errors.Is(err, redis.Nil) {
			t.Fatalf("err = %v, want a connection error", err)
		}
	}
}

func TestClosedAndCancelled(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	defer func() { _ = client.Close() }()
	b := New(client, Options{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Do(ctx, func(p redis.Pipeliner) redis.Cmder { return p.Ping(ctx) }); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: err = %v", err)
	}
	b.Close()
	b.Close() // idempotent
	if err := b.Do(context.Background(), func(p redis.Pipeliner) redis.Cmder { return p.Ping(ctx) }); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: err = %v", err)
	}
}
