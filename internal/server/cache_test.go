package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/cache"
	"github.com/SadisticGG/switchyard/internal/embed"
)

func withCache(o *Options) {
	o.Cache = cache.New(cache.Options{
		Exact: cache.NewMemoryExact(100), ExactTTL: time.Hour,
		Semantic: cache.NewMemorySemantic(100), Embedder: embed.NewMock(256), Threshold: 0.9, SemanticTTL: time.Hour,
	})
}

const (
	cacheQ      = `{"model":"demo","messages":[{"role":"user","content":"Explain what an LLM gateway does"}]}`
	cacheQ2     = `{"model":"demo","messages":[{"role":"user","content":"Please explain what an LLM gateway does"}]}`
	cacheOther  = `{"model":"demo","messages":[{"role":"user","content":"Explain what an API gateway does"}]}`
	cacheStream = `{"model":"demo","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"Explain what an LLM gateway does"}]}`
)

func TestCacheExactAndSemanticHits(t *testing.T) {
	env := newTestEnv(t, true, withCache)
	_, secret := createKey(t, env, `{"name":"a"}`)

	first := chat(t, env.srv, secret, cacheQ)
	if got := first.Header.Get(HeaderCache); got != "miss" {
		t.Fatalf("first request: cache = %q", got)
	}
	want := decode[api.ChatResponse](t, first)
	env.settle(t)

	exact := chat(t, env.srv, secret, cacheQ)
	if exact.Header.Get(HeaderCache) != "exact-hit" || exact.Header.Get(HeaderProvider) != "steady" {
		t.Fatalf("repeat: cache=%q provider=%q", exact.Header.Get(HeaderCache), exact.Header.Get(HeaderProvider))
	}
	if got := decode[api.ChatResponse](t, exact); got.ID != want.ID || got.Choices[0].Message.Content != want.Choices[0].Message.Content {
		t.Errorf("cached body differs: %+v", got)
	}

	semantic := chat(t, env.srv, secret, cacheQ2)
	if semantic.Header.Get(HeaderCache) != "semantic-hit" || semantic.Header.Get(HeaderCacheSimilarity) == "" {
		t.Errorf("paraphrase: cache=%q similarity=%q", semantic.Header.Get(HeaderCache), semantic.Header.Get(HeaderCacheSimilarity))
	}
	if got := chat(t, env.srv, secret, cacheOther).Header.Get(HeaderCache); got != "miss" {
		t.Errorf("different question: cache = %q", got)
	}

	// Hits are free and record what they saved.
	env.flush(t)
	var hits, saved, cost int64
	for _, e := range env.usage.Events() {
		if e.Cache != "" {
			hits++
			saved += e.SavedMicros
			cost += e.CostMicros
		}
	}
	if hits != 2 || cost != 0 || saved != 2*firstCost(t, env) {
		t.Errorf("hits=%d cost=%d saved=%d", hits, cost, saved)
	}
}

// firstCost is the cost of the first (uncached) request.
func firstCost(t *testing.T, env *testEnv) int64 {
	t.Helper()
	for _, e := range env.usage.Events() {
		if e.Cache == "" && e.Status == http.StatusOK {
			return e.CostMicros
		}
	}
	t.Fatal("no uncached request")
	return 0
}

func TestCacheStreams(t *testing.T) {
	env := newTestEnv(t, false, withCache)

	// A streamed miss is assembled and cached...
	resp := chat(t, env.srv, "", cacheStream)
	text, _, done := readStream(t, resp)
	if resp.Header.Get(HeaderCache) != "miss" || !done {
		t.Fatalf("stream miss: cache=%q done=%v", resp.Header.Get(HeaderCache), done)
	}
	env.settle(t)

	// ...serves a plain request...
	plain := chat(t, env.srv, "", cacheQ)
	if plain.Header.Get(HeaderCache) != "exact-hit" {
		t.Fatalf("plain after stream: cache = %q", plain.Header.Get(HeaderCache))
	}
	if got := decode[api.ChatResponse](t, plain); got.Choices[0].Message.Content != text {
		t.Errorf("assembled content = %q, streamed %q", got.Choices[0].Message.Content, text)
	}

	// ...and is replayed as a stream, usage chunk included.
	replay := chat(t, env.srv, "", cacheStream)
	again, sawUsage, done := readStream(t, replay)
	if replay.Header.Get(HeaderCache) != "exact-hit" || again != text || !sawUsage || !done {
		t.Errorf("replay: cache=%q text=%q usage=%v done=%v", replay.Header.Get(HeaderCache), again, sawUsage, done)
	}
}

func TestCacheControlAndIsolation(t *testing.T) {
	env := newTestEnv(t, true, withCache)
	_, a := createKey(t, env, `{"name":"a"}`)
	_, b := createKey(t, env, `{"name":"b"}`)
	chat(t, env.srv, a, cacheQ)
	env.settle(t)

	if got := chat(t, env.srv, b, cacheQ).Header.Get(HeaderCache); got != "miss" {
		t.Errorf("another key: cache = %q, want miss (caches are per key)", got)
	}

	req := func(cc string) *http.Response {
		r, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/v1/chat/completions", strings.NewReader(cacheQ))
		r.Header.Set("Authorization", "Bearer "+a)
		r.Header.Set("Cache-Control", cc)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if got := req("no-store").Header.Get(HeaderCache); got != "bypass" {
		t.Errorf("no-store: cache = %q", got)
	}
	if got := req("no-cache").Header.Get(HeaderCache); got != "miss" {
		t.Errorf("no-cache: cache = %q", got)
	}
}

func TestCacheHitIgnoresSpentBudget(t *testing.T) {
	env := newTestEnv(t, true, withCache)
	// Budget of $10: the first answer costs $14 (a dollar per word).
	_, secret := createKey(t, env, `{"name":"a","monthly_budget_usd":10}`)
	chat(t, env.srv, secret, cacheQ)
	env.settle(t)
	env.flush(t)

	if resp := chat(t, env.srv, secret, cacheOther); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("new question over budget: status %d", resp.StatusCode)
	}
	if resp := chat(t, env.srv, secret, cacheQ); resp.StatusCode != http.StatusOK || resp.Header.Get(HeaderCache) != "exact-hit" {
		t.Errorf("cached answer over budget: status %d cache %q", resp.StatusCode, resp.Header.Get(HeaderCache))
	}
}
