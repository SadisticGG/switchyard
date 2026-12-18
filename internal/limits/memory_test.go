package limits

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemoryRateLimiter(t *testing.T) {
	ctx := context.Background()
	l := NewMemoryRateLimiter()
	now := time.Date(2026, 12, 14, 10, 0, 50, 0, time.UTC)
	l.now = func() time.Time { return now }

	for i := range 3 {
		d, _ := l.Allow(ctx, "k", 3)
		if !d.Allowed || d.Remaining != 2-i {
			t.Fatalf("request %d: %+v", i, d)
		}
	}
	d, _ := l.Allow(ctx, "k", 3)
	if d.Allowed || d.RetryAfter != 10*time.Second {
		t.Errorf("4th request: %+v, want denied with 10s retry", d)
	}
	if d, _ := l.Allow(ctx, "other", 3); !d.Allowed {
		t.Error("keys must have separate windows")
	}

	now = now.Add(10 * time.Second) // next minute
	if d, _ := l.Allow(ctx, "k", 3); !d.Allowed {
		t.Error("new window must reset the counter")
	}
}

func TestMemoryBudget(t *testing.T) {
	ctx := context.Background()
	loads := 0
	b := NewMemoryBudget(func(_ context.Context, keyID string, since time.Time) (int64, error) {
		loads++
		if since.Day() != 1 || since.Hour() != 0 {
			t.Errorf("source called with since = %v", since)
		}
		return 100, nil
	})
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }

	_ = b.Add(ctx, "k", 50) // counter not loaded yet: ignored, the source has it
	if v, _ := b.Spent(ctx, "k"); v != 100 {
		t.Errorf("spent = %d, want 100 from source", v)
	}
	_ = b.Add(ctx, "k", 25)
	if v, _ := b.Spent(ctx, "k"); v != 125 || loads != 1 {
		t.Errorf("spent = %d (loads %d), want 125 from counter", v, loads)
	}

	now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) // new month: reload
	if _, _ = b.Spent(ctx, "k"); loads != 2 {
		t.Errorf("loads = %d, want reload in a new month", loads)
	}
}

func TestMemoryBudgetSourceError(t *testing.T) {
	b := NewMemoryBudget(func(context.Context, string, time.Time) (int64, error) {
		return 0, errors.New("db down")
	})
	if _, err := b.Spent(context.Background(), "k"); err == nil {
		t.Error("expected source error")
	}
}
