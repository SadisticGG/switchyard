package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/router"
	"github.com/SadisticGG/switchyard/internal/usage"
)

// upstreamEnv puts the gateway in front of a fake OpenAI-compatible server at
// $1 per token, and returns events recorded once every request is done.
func upstreamEnv(t *testing.T, upstream http.HandlerFunc) (url string, events func() usage.Summary) {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	p, err := provider.New(config.Provider{Name: "up", Type: config.TypeOpenAI, BaseURL: up.URL, APIKey: "k", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt, err := router.New([]config.Model{{Name: "m", Targets: []config.Target{{Provider: "up", Model: "real"}}}},
		map[string]provider.Provider{"up": p}, logger)
	if err != nil {
		t.Fatal(err)
	}
	store := usage.NewMemoryStore()
	rec := usage.NewRecorder(store, logger, usage.RecorderOptions{})
	srv := httptest.NewServer(New(Options{
		Router: rt, Logger: logger, Usage: store, Recorder: rec,
		Pricing: usage.NewPricing([]config.Price{{Provider: "up", Model: "real", Input: 1e6, Output: 1e6}}),
	}))
	return srv.URL, func() usage.Summary {
		srv.Close() // waits for handlers
		if err := rec.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		s, _ := store.Summary(context.Background(), "", time.Time{})
		return s
	}
}

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// Hanging up before the final usage chunk must not make the answer free.
func TestAbandonedStreamIsBilled(t *testing.T) {
	url, events := upstreamEnv(t, func(w http.ResponseWriter, r *http.Request) {
		for range 10 {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"word\"}}]}\n\n")
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done() // the usage chunk never comes
	})
	resp := post(t, url, `{"model":"m","stream":true,"messages":[{"role":"user","content":"12345678"}]}`)
	_, _ = io.ReadFull(resp.Body, make([]byte, 200))
	_ = resp.Body.Close()

	s := events()
	if s.PromptTokens != 2 || s.CompletionTokens < 1 || s.CostMicros != (s.PromptTokens+s.CompletionTokens)*1e6 {
		t.Errorf("usage = %+v, want the prompt and the delivered chunks billed", s)
	}
}

// A provider that never reports usage is billed by estimate, streamed or not.
func TestMissingUsageIsEstimated(t *testing.T) {
	url, events := upstreamEnv(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Stream bool }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Stream {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"12345678\"}}]}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"12345678"}}]}`)
	})
	for _, stream := range []string{"true", "false"} {
		resp := post(t, url, `{"model":"m","stream":`+stream+`,"messages":[{"role":"user","content":"1234"}]}`)
		_, _ = io.Copy(io.Discard, resp.Body)
	}
	if s := events(); s.PromptTokens != 2 || s.CompletionTokens != 4 {
		t.Errorf("usage = %+v, want 2 prompt and 4 completion tokens", s)
	}
}

// Usage the provider did report is taken as is, never replaced by an estimate.
func TestReportedUsageWins(t *testing.T) {
	url, events := upstreamEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a long answer of many bytes\"}}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\ndata: [DONE]\n\n")
	})
	_, _ = io.Copy(io.Discard, post(t, url, `{"model":"m","stream":true,"messages":[{"role":"user","content":"a long question"}]}`).Body)
	if s := events(); s.PromptTokens != 1 || s.CompletionTokens != 1 {
		t.Errorf("usage = %+v", s)
	}
}

func TestValidRequestID(t *testing.T) {
	for id, want := range map[string]bool{
		"7f3c-1.a_B:/+=@|": true, "": false, "\xff": false, "a b": false, "\u00e9": false, strings.Repeat("a", 129): false,
	} {
		if got := validRequestID(id); got != want {
			t.Errorf("validRequestID(%q) = %v", id, got)
		}
	}
}
