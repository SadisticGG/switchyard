package cache

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/embed"
)

func req(t *testing.T, body string) *api.ChatRequest {
	t.Helper()
	r, err := api.ParseChatRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func key(t *testing.T, scope, body string) Key {
	t.Helper()
	k, err := KeyFor(scope, req(t, body))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKeyFor(t *testing.T) {
	base := key(t, "s", `{"model":"m","temperature":0.2,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`)

	same := []string{
		// field order and whitespace
		`{ "messages":[{"content":"be brief","role":"system"},{"role":"user","content":"hi"}], "temperature":0.2, "model":"m"}`,
		// delivery-only fields
		`{"model":"m","temperature":0.2,"stream":true,"stream_options":{"include_usage":true},"user":"u1","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`,
	}
	for _, b := range same {
		if k := key(t, "s", b); k.Exact != base.Exact || k.Context != base.Context {
			t.Errorf("key changed for %s", b)
		}
	}

	if key(t, "other", `{"model":"m","temperature":0.2,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`).Exact == base.Exact {
		t.Error("scopes must not share keys")
	}

	// Another question in the same context: exact differs, context is shared.
	q := key(t, "s", `{"model":"m","temperature":0.2,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hello there"}]}`)
	if q.Exact == base.Exact || q.Context != base.Context || q.Prompt != "hello there" {
		t.Errorf("new question: %+v", q)
	}

	// Anything else that shapes the answer changes the context too.
	for _, b := range []string{
		`{"model":"m","temperature":0.9,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`,
		`{"model":"m","temperature":0.2,"messages":[{"role":"system","content":"be verbose"},{"role":"user","content":"hi"}]}`,
		`{"model":"other","temperature":0.2,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`,
	} {
		if key(t, "s", b).Context == base.Context {
			t.Errorf("context should differ for %s", b)
		}
	}

	// Not eligible for semantic matching.
	for _, b := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":"   "}]}`,
	} {
		if k := key(t, "s", b); k.Context != "" || k.Exact == "" {
			t.Errorf("semantic should be off for %s: %+v", b, k)
		}
	}
}

func TestAssemblerRoundTrip(t *testing.T) {
	a := NewAssembler()
	for _, c := range []string{
		`{"id":"c1","created":7,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
		`{"id":"c1","created":7,"model":"m","choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`,
		`{"id":"c1","created":7,"model":"m","choices":[{"index":0,"delta":{"content":"lo","refusal":null},"finish_reason":null}]}`,
		`{"id":"c1","created":7,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"id":"c1","created":7,"model":"m","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`,
	} {
		a.Add([]byte(c))
	}
	u := &api.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}
	body, ok := a.Result(u)
	if !ok {
		t.Fatal("stream should be cacheable")
	}
	var resp api.ChatResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ID != "c1" || resp.Object != "chat.completion" || resp.Choices[0].Message.Content != "Hello" ||
		resp.Choices[0].FinishReason != "stop" || resp.Usage.TotalTokens != 3 {
		t.Fatalf("assembled = %s", body)
	}

	// Replaying the entry yields the same text.
	chunks, ok := (&Entry{Body: body}).Chunks(true)
	if !ok {
		t.Fatal("entry should be replayable")
	}
	b := NewAssembler()
	for _, c := range chunks {
		b.Add(c)
	}
	again, _ := b.Result(u)
	if string(again) != string(body) {
		t.Errorf("replay round trip:\n%s\n%s", again, body)
	}
	if !strings.Contains(string(chunks[len(chunks)-1]), `"total_tokens":3`) {
		t.Error("last chunk should carry usage when asked for")
	}
}

func TestAssemblerGivesUp(t *testing.T) {
	tests := map[string][]string{
		"tool calls": {`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"f"}}]},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`},
		"unfinished": {`{"choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`},
		"garbage":    {`not json`},
		"empty":      {},
	}
	for name, chunks := range tests {
		a := NewAssembler()
		for _, c := range chunks {
			a.Add([]byte(c))
		}
		if _, ok := a.Result(nil); ok {
			t.Errorf("%s: should not be cacheable", name)
		}
	}
}

func TestReplayable(t *testing.T) {
	text := &Entry{Body: json.RawMessage(`{"choices":[{"index":0,"message":{"role":"assistant","content":"hi","refusal":null,"annotations":[]},"finish_reason":"stop"}]}`)}
	tools := &Entry{Body: json.RawMessage(`{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"x"}]},"finish_reason":"tool_calls"}]}`)}
	if !text.Replayable() || tools.Replayable() {
		t.Errorf("replayable: text=%v tools=%v", text.Replayable(), tools.Replayable())
	}
}

func TestMemoryExactLRUAndExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	s := NewMemoryExact(2)
	s.now = func() time.Time { return now }
	e := func(s string) *Entry { return &Entry{Provider: s} }

	_ = s.Set(ctx, "a", e("a"), time.Minute)
	_ = s.Set(ctx, "b", e("b"), time.Minute)
	if got, _ := s.Get(ctx, "a"); got == nil { // touch a: b is now least recently used
		t.Fatal("a missing")
	}
	_ = s.Set(ctx, "c", e("c"), time.Minute)
	if got, _ := s.Get(ctx, "b"); got != nil {
		t.Error("b should have been evicted")
	}
	if got, _ := s.Get(ctx, "a"); got == nil {
		t.Error("a should have survived")
	}
	now = now.Add(2 * time.Minute)
	if got, _ := s.Get(ctx, "c"); got != nil {
		t.Error("c should have expired")
	}
}

func TestMemorySemantic(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	s := NewMemorySemantic(2)
	s.now = func() time.Time { return now }

	if e, _, _ := s.Nearest(ctx, "c", []float32{1, 0}); e != nil {
		t.Fatal("empty store returned an entry")
	}
	_ = s.Put(ctx, "c", "x", []float32{1, 0}, &Entry{Provider: "x"}, time.Minute)
	_ = s.Put(ctx, "c", "y", []float32{0, 1}, &Entry{Provider: "y"}, time.Hour)
	_ = s.Put(ctx, "other", "z", []float32{0.6, 0.8}, &Entry{Provider: "z"}, time.Hour)

	e, sim, _ := s.Nearest(ctx, "c", []float32{0.8, 0.6})
	if e.Provider != "x" || sim < 0.79 || sim > 0.81 {
		t.Errorf("nearest = %s %.3f", e.Provider, sim)
	}
	now = now.Add(2 * time.Minute) // x expires
	if e, _, _ := s.Nearest(ctx, "c", []float32{0.8, 0.6}); e.Provider != "y" {
		t.Errorf("after expiry nearest = %s", e.Provider)
	}
}

// recorder captures observer events.
type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) add(s string) { r.mu.Lock(); r.events = append(r.events, s); r.mu.Unlock() }
func (r *recorder) ObserveCacheLookup(kind, result string) {
	r.add("lookup:" + kind + ":" + result)
}
func (r *recorder) ObserveCacheWrite(kind, result string) { r.add("write:" + kind + ":" + result) }
func (r *recorder) ObserveSemanticSimilarity(float64)     {}
func (r *recorder) ObserveEmbedding(time.Duration, error) {}
func (r *recorder) has(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e == s {
			return true
		}
	}
	return false
}

func newCache(obs Observer, exact ExactStore) *Cache {
	return New(Options{
		Exact: exact, ExactTTL: time.Hour,
		Semantic: NewMemorySemantic(100), Embedder: embed.NewMock(256), Threshold: 0.8, SemanticTTL: time.Hour,
		Observer: obs,
	})
}

const (
	question   = `{"model":"m","messages":[{"role":"user","content":"What is the capital of France?"}]}`
	paraphrase = `{"model":"m","messages":[{"role":"user","content":"what's the capital of france"}]}`
	unrelated  = `{"model":"m","messages":[{"role":"user","content":"Write a haiku about load balancers"}]}`
)

var answer = &Entry{
	Body:     json.RawMessage(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Paris."},"finish_reason":"stop"}]}`),
	Provider: "p", Model: "m1", CostMicros: 42,
}

func TestCacheExactThenSemantic(t *testing.T) {
	ctx := context.Background()
	obs := &recorder{}
	c := newCache(obs, NewMemoryExact(100))

	l := c.Lookup(ctx, "s", req(t, question), ModeReadWrite)
	if l == nil || l.Hit != nil {
		t.Fatalf("first lookup should miss: %+v", l)
	}
	c.Store(ctx, l, answer)
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}

	if l := c.Lookup(ctx, "s", req(t, question), ModeReadWrite); l.Hit == nil || l.Kind != KindExact {
		t.Errorf("same question: %+v", l)
	}
	l = c.Lookup(ctx, "s", req(t, paraphrase), ModeReadWrite)
	if l.Hit == nil || l.Kind != KindSemantic || l.Similarity < 0.8 {
		t.Errorf("paraphrase: kind=%q similarity=%.3f", l.Kind, l.Similarity)
	}
	if l := c.Lookup(ctx, "s", req(t, unrelated), ModeReadWrite); l.Hit != nil {
		t.Errorf("unrelated question hit with similarity %.3f", l.Similarity)
	}
	if l := c.Lookup(ctx, "other-key", req(t, question), ModeReadWrite); l.Hit != nil {
		t.Error("another scope must not see the entry")
	}
	for _, want := range []string{"lookup:exact:miss", "lookup:semantic:miss", "write:exact:ok", "write:semantic:ok", "lookup:exact:hit", "lookup:semantic:hit"} {
		if !obs.has(want) {
			t.Errorf("missing event %s", want)
		}
	}
}

func TestCacheModesAndStreams(t *testing.T) {
	ctx := context.Background()
	c := newCache(nil, NewMemoryExact(100))

	if c.Lookup(ctx, "s", req(t, question), ModeOff) != nil {
		t.Error("no-store must bypass the cache")
	}
	l := c.Lookup(ctx, "s", req(t, question), ModeWriteOnly)
	c.Store(ctx, l, answer)
	_ = c.Close(ctx)
	if l := c.Lookup(ctx, "s", req(t, question), ModeWriteOnly); l.Hit != nil {
		t.Error("no-cache must not serve hits")
	}
	if l := c.Lookup(ctx, "s", req(t, paraphrase), ModeReadWrite); l.Hit == nil {
		t.Error("a write-only lookup should still populate the semantic cache")
	}

	// A tool-call answer serves plain requests but not streams.
	tool := `{"model":"m","messages":[{"role":"user","content":"call the tool"}]}`
	l = c.Lookup(ctx, "s", req(t, tool), ModeReadWrite)
	c.Store(ctx, l, &Entry{Body: json.RawMessage(`{"choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"t"}]},"finish_reason":"tool_calls"}]}`)})
	_ = c.Close(ctx)
	if l := c.Lookup(ctx, "s", req(t, tool), ModeReadWrite); l.Hit == nil {
		t.Error("non-streaming request should hit")
	}
	streamTool := `{"model":"m","stream":true,"messages":[{"role":"user","content":"call the tool"}]}`
	if l := c.Lookup(ctx, "s", req(t, streamTool), ModeReadWrite); l.Hit != nil {
		t.Error("streaming request must not hit a non-replayable entry")
	}
}

type failingStore struct{}

func (failingStore) Get(context.Context, string) (*Entry, error) {
	return nil, errors.New("redis down")
}
func (failingStore) Set(context.Context, string, *Entry, time.Duration) error {
	return errors.New("redis down")
}

func TestCacheFailsOpen(t *testing.T) {
	ctx := context.Background()
	obs := &recorder{}
	c := newCache(obs, failingStore{})
	l := c.Lookup(ctx, "s", req(t, question), ModeReadWrite)
	if l == nil || l.Hit != nil {
		t.Fatalf("a broken store must look like a miss: %+v", l)
	}
	c.Store(ctx, l, answer)
	_ = c.Close(ctx)
	if !obs.has("lookup:exact:error") || !obs.has("write:exact:error") {
		t.Errorf("events = %v", obs.events)
	}
	// The semantic layer still works.
	if l := c.Lookup(ctx, "s", req(t, paraphrase), ModeReadWrite); l.Hit == nil {
		t.Error("semantic cache should still serve")
	}
}

func TestNilCache(t *testing.T) {
	var c *Cache
	if c.Lookup(context.Background(), "s", req(t, question), ModeReadWrite) != nil {
		t.Error("nil cache returned a lookup")
	}
	c.Store(context.Background(), nil, answer)
	if err := c.Close(context.Background()); err != nil {
		t.Error(err)
	}
	if New(Options{}) != nil {
		t.Error("New without stores should return nil")
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{
		"": ModeReadWrite, "max-age=0": ModeReadWrite, "no-cache": ModeWriteOnly,
		"No-Store": ModeOff, "no-cache, no-store": ModeOff,
	} {
		if got := ParseMode(in); got != want {
			t.Errorf("ParseMode(%q) = %v, want %v", in, got, want)
		}
	}
}
