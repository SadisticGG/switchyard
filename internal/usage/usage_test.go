package usage

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/config"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestPricingCost(t *testing.T) {
	p := NewPricing([]config.Price{{Provider: "openai", Model: "gpt", Input: 2.5, Output: 10}})

	cost, ok := p.Cost("openai", "gpt", &api.Usage{PromptTokens: 1000, CompletionTokens: 500})
	// 1000 * 2.5 + 500 * 10 = 7500 micro-USD = $0.0075
	if !ok || cost != 7500 {
		t.Errorf("cost = %d, %v", cost, ok)
	}
	if cost, ok := p.Cost("openai", "other", &api.Usage{PromptTokens: 1}); ok || cost != 0 {
		t.Errorf("unknown model: %d, %v", cost, ok)
	}
	if cost, _ := p.Cost("openai", "gpt", nil); cost != 0 {
		t.Errorf("nil usage: %d", cost)
	}
}

func TestMonthStartAndConversions(t *testing.T) {
	tz := time.FixedZone("UTC+5", 5*3600)
	// 03:00 on Jan 1st in UTC+5 is still Dec 31st in UTC.
	got := MonthStart(time.Date(2027, 1, 1, 3, 0, 0, 0, tz))
	if want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("MonthStart = %v, want %v", got, want)
	}
	if USDToMicros(1.5) != 1_500_000 || MicrosToUSD(250_000) != 0.25 {
		t.Error("conversion mismatch")
	}
}

func TestMemoryStoreSummary(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	since := time.Unix(1000, 0)
	_ = s.WriteEvents(ctx, []Event{
		{KeyID: "a", PromptTokens: 1, CompletionTokens: 2, CostMicros: 10, CreatedAt: since},
		{KeyID: "a", PromptTokens: 3, CompletionTokens: 4, CostMicros: 20, CreatedAt: since.Add(time.Hour)},
		{KeyID: "a", CostMicros: 1000, CreatedAt: since.Add(-time.Second)}, // before period
		{KeyID: "b", CostMicros: 1000, CreatedAt: since},                   // other key
	})
	sum, _ := s.Summary(ctx, "a", since)
	if sum != (Summary{Requests: 2, PromptTokens: 4, CompletionTokens: 6, CostMicros: 30}) {
		t.Errorf("summary = %+v", sum)
	}
}

// blockingStore lets a test control when writes complete.
type blockingStore struct {
	MemoryStore
	mu      sync.Mutex
	batches []int
	release chan struct{}
	fail    bool
}

func (b *blockingStore) WriteEvents(ctx context.Context, events []Event) error {
	if b.release != nil {
		<-b.release
	}
	b.mu.Lock()
	b.batches = append(b.batches, len(events))
	b.mu.Unlock()
	if b.fail {
		return errors.New("db down")
	}
	return b.MemoryStore.WriteEvents(ctx, events)
}

func TestRecorderBatchesAndFlushesOnClose(t *testing.T) {
	store := &blockingStore{}
	r := NewRecorder(store, discard, RecorderOptions{BatchSize: 3, FlushInterval: time.Hour})
	for range 7 {
		r.Record(Event{KeyID: "a"})
	}
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(store.Events()); got != 7 {
		t.Errorf("stored %d events, want 7", got)
	}
	if len(store.batches) != 3 || store.batches[0] != 3 || store.batches[2] != 1 {
		t.Errorf("batches = %v, want [3 3 1]", store.batches)
	}

	r.Record(Event{}) // after Close: dropped, must not panic
	if r.Dropped() != 1 {
		t.Errorf("dropped = %d", r.Dropped())
	}
}

func TestRecorderFlushesOnInterval(t *testing.T) {
	store := &blockingStore{}
	r := NewRecorder(store, discard, RecorderOptions{BatchSize: 100, FlushInterval: 5 * time.Millisecond})
	defer r.Close(context.Background()) //nolint:errcheck

	r.Record(Event{})
	deadline := time.Now().Add(2 * time.Second)
	for len(store.Events()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("event was not flushed by the ticker")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRecorderNeverBlocks(t *testing.T) {
	store := &blockingStore{release: make(chan struct{})}
	r := NewRecorder(store, discard, RecorderOptions{Buffer: 2, BatchSize: 1, FlushInterval: time.Hour})

	done := make(chan struct{})
	go func() {
		for range 10 {
			r.Record(Event{})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Record blocked while the store was stuck")
	}
	if r.Dropped() == 0 {
		t.Error("expected dropped events with a full buffer")
	}
	close(store.release)
	_ = r.Close(context.Background())
}

func TestRecorderSurvivesStoreErrors(t *testing.T) {
	store := &blockingStore{fail: true}
	r := NewRecorder(store, discard, RecorderOptions{BatchSize: 1})
	r.Record(Event{})
	r.Record(Event{})
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.batches) != 2 {
		t.Errorf("writes = %v, want two attempts", store.batches)
	}
}
