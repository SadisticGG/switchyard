package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SadisticGG/switchyard/internal/api"
)

func mustRequest(t *testing.T, body string) *api.ChatRequest {
	t.Helper()
	req, err := api.ParseChatRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestOpenAICompletePassesBodyThrough(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"id":"x","choices":[]}`)
	}))
	defer srv.Close()

	p := NewOpenAI("openai", srv.URL+"/v1/", "sk-test", true, srv.Client())
	req := mustRequest(t, `{"model":"alias","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_object"}}`)
	resp, err := p.Complete(context.Background(), req, "gpt-x")
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != `{"id":"x","choices":[]}` {
		t.Errorf("body = %s", resp.Body)
	}
	if got["model"] != "gpt-x" || got["response_format"] == nil {
		t.Errorf("upstream got %v", got)
	}
}

func TestOpenAIStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": comment\n\ndata: {\"n\":1}\n\ndata: {\"n\":2}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	p := NewOpenAI("openai", srv.URL, "", true, srv.Client())
	s, err := p.Stream(context.Background(), mustRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "m")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var chunks []string
	for {
		c, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, string(c))
	}
	if len(chunks) != 2 || chunks[0] != `{"n":1}` || chunks[1] != `{"n":2}` {
		t.Errorf("chunks = %v", chunks)
	}
}

func TestOpenAIErrorClassification(t *testing.T) {
	tests := []struct {
		status    int
		retryable bool
	}{
		{http.StatusBadRequest, false},
		{http.StatusUnauthorized, false},
		{http.StatusTooManyRequests, true},
		{http.StatusInternalServerError, true},
		{http.StatusServiceUnavailable, true},
	}
	for _, tt := range tests {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tt.status)
			_, _ = io.WriteString(w, `{"error":{"message":"nope"}}`)
		}))
		p := NewOpenAI("openai", srv.URL, "", true, srv.Client())
		_, err := p.Complete(context.Background(), mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), "m")
		srv.Close()

		var pe *Error
		if !errors.As(err, &pe) {
			t.Fatalf("status %d: err = %v, want *Error", tt.status, err)
		}
		if pe.StatusCode != tt.status || pe.Message != "nope" || pe.Retryable() != tt.retryable {
			t.Errorf("status %d: got %+v retryable=%v", tt.status, pe, pe.Retryable())
		}
	}
}

func TestTransportErrorIsRetryable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens any more

	p := NewOpenAI("openai", url, "", true, http.DefaultClient)
	_, err := p.Complete(context.Background(), mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), "m")
	if !IsRetryable(err) {
		t.Errorf("err = %v, want retryable", err)
	}
}

func TestOpenAIUsage(t *testing.T) {
	var sentOptions []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sentOptions = append(sentOptions, body["stream_options"])
		if body["stream"] != true {
			_, _ = io.WriteString(w, `{"id":"x","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":6,\"total_tokens\":11}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	p := NewOpenAI("openai", srv.URL, "", true, srv.Client())
	ctx := context.Background()

	resp, err := p.Complete(ctx, mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), "m")
	if err != nil || resp.Usage == nil || resp.Usage.TotalTokens != 7 {
		t.Fatalf("non-stream usage = %+v, %v", resp, err)
	}

	countChunks := func(body string) (int, *api.Usage) {
		s, err := p.Stream(ctx, mustRequest(t, body), "m")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		n := 0
		for {
			if _, err := s.Recv(); errors.Is(err, io.EOF) {
				return n, s.Usage()
			} else if err != nil {
				t.Fatal(err)
			}
			n++
		}
	}

	// Client did not ask for usage: the gateway asks for it, then hides the usage chunk.
	n, u := countChunks(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if n != 1 || u == nil || u.TotalTokens != 11 {
		t.Errorf("hidden usage: chunks=%d usage=%+v", n, u)
	}
	// Client asked for usage: the chunk is forwarded.
	n, _ = countChunks(`{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	if n != 2 {
		t.Errorf("requested usage: chunks=%d, want 2", n)
	}
	if opts, ok := sentOptions[1].(map[string]any); !ok || opts["include_usage"] != true {
		t.Errorf("upstream stream_options = %v", sentOptions[1])
	}
}

func TestPing(t *testing.T) {
	var gotPath, gotAuth, gotKey string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotKey = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("x-api-key")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
	}))
	defer srv.Close()
	ctx := context.Background()

	oa := NewOpenAI("oa", srv.URL+"/v1", "sk-test", false, srv.Client())
	if err := oa.Ping(ctx); err != nil || gotPath != "/v1/models" || gotAuth != "Bearer sk-test" {
		t.Errorf("openai ping: err %v, path %s, auth %q", err, gotPath, gotAuth)
	}
	an := NewAnthropic("an", srv.URL, "ak-test", 1024, srv.Client())
	if err := an.Ping(ctx); err != nil || gotPath != "/v1/models" || gotKey != "ak-test" {
		t.Errorf("anthropic ping: err %v, path %s, key %q", err, gotPath, gotKey)
	}

	status = http.StatusServiceUnavailable
	err := oa.Ping(ctx)
	var pe *Error
	if !errors.As(err, &pe) || pe.StatusCode != 503 || pe.Message != "overloaded" {
		t.Errorf("failed ping: %v", err)
	}
}
