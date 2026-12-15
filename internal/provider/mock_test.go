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
