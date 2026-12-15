package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
)

func TestAnthropicTranslateRequest(t *testing.T) {
	p := NewAnthropic("claude", "", "", 1000, nil)
	req := mustRequest(t, `{
		"model": "alias",
		"messages": [
			{"role": "system", "content": "be brief"},
			{"role": "user", "content": [{"type":"text","text":"hi"}]},
			{"role": "assistant", "content": "hello"},
			{"role": "user", "content": "bye"}
		],
		"temperature": 1.5,
		"max_tokens": 50,
		"stop": ["END"]
	}`)
	got, err := p.translateRequest(req, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "claude-x" || got.System != "be brief" || got.MaxTokens != 50 {
		t.Errorf("got %+v", got)
	}
	if *got.Temperature != 1 {
		t.Errorf("temperature = %v, want clamped to 1", *got.Temperature)
	}
	if len(got.Messages) != 3 || got.Messages[0].Content != "hi" || got.Messages[2].Role != "user" {
		t.Errorf("messages = %+v", got.Messages)
	}
	if len(got.StopSequences) != 1 {
		t.Errorf("stop = %v", got.StopSequences)
	}

	withDefault, _ := p.translateRequest(mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"x"}]}`), "c")
	if withDefault.MaxTokens != 1000 {
		t.Errorf("default max tokens = %d", withDefault.MaxTokens)
	}
}

func TestAnthropicTranslateRequestUnsupported(t *testing.T) {
	p := NewAnthropic("claude", "", "", 1000, nil)
	for _, body := range []string{
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
		`{"model":"m","messages":[{"role":"tool","content":"x"}]}`,
		`{"model":"m","messages":[{"role":"system","content":"only system"}]}`,
	} {
		_, err := p.translateRequest(mustRequest(t, body), "c")
		var pe *Error
		if !errors.As(err, &pe) || !pe.Unsupported || !pe.Retryable() {
			t.Errorf("%s: err = %v, want unsupported retryable error", body, err)
		}
	}
}

func TestAnthropicComplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "key" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("unexpected request %s %v", r.URL.Path, r.Header)
		}
		_, _ = io.WriteString(w, `{"id":"msg_1","model":"claude-x","content":[{"type":"text","text":"Hi "},{"type":"text","text":"there"}],
			"stop_reason":"max_tokens","usage":{"input_tokens":3,"output_tokens":2}}`)
	}))
	defer srv.Close()

	p := NewAnthropic("claude", srv.URL, "key", 100, srv.Client())
	p.now = func() time.Time { return time.Unix(42, 0) }

	resp, err := p.Complete(context.Background(), mustRequest(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`), "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	var got api.ChatResponse
	if err := json.Unmarshal(resp.Body, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "msg_1" || got.Created != 42 || got.Object != "chat.completion" {
		t.Errorf("got %+v", got)
	}
	if c := got.Choices[0]; c.Message.Content != "Hi there" || c.FinishReason != "length" {
		t.Errorf("choice = %+v", c)
	}
	if got.Usage.TotalTokens != 5 {
		t.Errorf("usage = %+v", got.Usage)
	}
}

const anthropicStreamBody = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"claude-x","usage":{"input_tokens":3}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: ping
data: {"type":"ping"}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, anthropicStreamBody)
	}))
	defer srv.Close()

	p := NewAnthropic("claude", srv.URL, "key", 100, srv.Client())
	s, err := p.Stream(context.Background(), mustRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var (
		text   strings.Builder
		roles  []string
		finish string
	)
	for {
		raw, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var c api.ChatChunk
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if c.ID != "msg_1" || c.Object != "chat.completion.chunk" {
			t.Errorf("chunk header = %+v", c)
		}
		d := c.Choices[0]
		if d.Delta.Role != "" {
			roles = append(roles, d.Delta.Role)
		}
		text.WriteString(d.Delta.Content)
		if d.FinishReason != nil {
			finish = *d.FinishReason
		}
	}
	if text.String() != "Hello" || len(roles) != 1 || finish != "stop" {
		t.Errorf("text=%q roles=%v finish=%q", text.String(), roles, finish)
	}
}

func TestAnthropicStreamTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"message\":{\"id\":\"m\"}}\n\n")
	}))
	defer srv.Close()

	p := NewAnthropic("claude", srv.URL, "key", 100, srv.Client())
	s, err := p.Stream(context.Background(), mustRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "c")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Recv(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Recv(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want unexpected EOF", err)
	}
}

func TestAnthropicStreamUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, anthropicStreamBody)
	}))
	defer srv.Close()
	p := NewAnthropic("claude", srv.URL, "key", 100, srv.Client())

	s, err := p.Stream(context.Background(), mustRequest(t, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`), "c")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var last api.ChatChunk
	for {
		raw, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &last)
	}
	if u := s.Usage(); u == nil || u.PromptTokens != 3 || u.CompletionTokens != 2 || u.TotalTokens != 5 {
		t.Errorf("usage = %+v", s.Usage())
	}
	if last.Usage == nil || last.Usage.TotalTokens != 5 {
		t.Errorf("final chunk usage = %+v, client asked for it", last.Usage)
	}
}
