package usage_test

import (
	"context"
	"testing"

	"github.com/SadisticGG/switchyard/internal/usage"
	"github.com/SadisticGG/switchyard/internal/usage/usagetest"
)

func TestMemoryReporter(t *testing.T) {
	s := usage.NewMemoryStore()
	if err := s.WriteEvents(context.Background(), usagetest.Fixture("key_a", "key_b")); err != nil {
		t.Fatal(err)
	}
	usagetest.Run(t, s, "key_a", "key_b")
}
