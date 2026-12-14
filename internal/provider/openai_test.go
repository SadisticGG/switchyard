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

	p := NewOpenAI("openai", srv.URL+"/v1/", "sk-test", srv.Client())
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

	p := NewOpenAI("openai", srv.URL, "", srv.Client())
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
		p := NewOpenAI("openai", srv.URL, "", srv.Client())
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

	p := NewOpenAI("openai", url, "", http.DefaultClient)
	_, err := p.Complete(context.Background(), mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), "m")
	if !IsRetryable(err) {
		t.Errorf("err = %v, want retryable", err)
	}
}
