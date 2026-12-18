package provider

import (
	"context"
	"testing"
	"time"
)

func TestMockChaos(t *testing.T) {
	req := mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	ctx := context.Background()

	always := NewMock("m", 0, 0).WithChaos(0, 1)
	never := NewMock("m", 0, 0).WithChaos(0, 0)
	for range 20 {
		if _, err := always.Complete(ctx, req, "x"); !IsRetryable(err) {
			t.Fatalf("fail_rate 1: err = %v, want retryable 503", err)
		}
		if _, err := never.Complete(ctx, req, "x"); err != nil {
			t.Fatalf("fail_rate 0: %v", err)
		}
	}

	jittery := NewMock("m", 5*time.Millisecond, 0).WithChaos(10*time.Millisecond, 0)
	for range 50 {
		if d := jittery.delay(); d < 5*time.Millisecond || d >= 15*time.Millisecond {
			t.Fatalf("delay %v outside [5ms, 15ms)", d)
		}
	}
}

func TestMockOutage(t *testing.T) {
	req := mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	ctx := context.Background()
	m := NewMock("m", 0, 0).WithOutage(time.Minute, 10*time.Second)
	now := m.start
	m.now = func() time.Time { return now }

	for _, tc := range []struct {
		at   time.Duration
		down bool
	}{{0, true}, {9 * time.Second, true}, {10 * time.Second, false}, {59 * time.Second, false}, {61 * time.Second, true}} {
		now = m.start.Add(tc.at)
		_, err := m.Complete(ctx, req, "x")
		if down := err != nil; down != tc.down || (down && !IsRetryable(err)) {
			t.Errorf("at %v: err = %v, want down=%v", tc.at, err, tc.down)
		}
		if down := m.Ping(ctx) != nil; down != tc.down {
			t.Errorf("at %v: ping down=%v", tc.at, down)
		}
	}
}
