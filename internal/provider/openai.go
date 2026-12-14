package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/sse"
)

// OpenAI talks to any OpenAI-compatible Chat Completions API:
// OpenAI, Gemini (OpenAI endpoint), Ollama, vLLM, OpenRouter and others.
// The request body is passed through as-is, with only "model" rewritten.
type OpenAI struct {
	name    string
	baseURL string
	apiKey  string
	client  *http.Client
}

// NewOpenAI returns an OpenAI-compatible provider.
func NewOpenAI(name, baseURL, apiKey string, client *http.Client) *OpenAI {
	return &OpenAI{name: name, baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, client: client}
}

// Name implements Provider.
func (p *OpenAI) Name() string { return p.name }

// Complete implements Provider.
func (p *OpenAI) Complete(ctx context.Context, req *api.ChatRequest, model string) (*Response, error) {
	resp, err := p.do(ctx, req, model)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &Error{Provider: p.name, Message: "read response", Err: err}
	}
	return &Response{Body: body}, nil
}

// Stream implements Provider.
func (p *OpenAI) Stream(ctx context.Context, req *api.ChatRequest, model string) (Stream, error) {
	resp, err := p.do(ctx, req, model)
	if err != nil {
		return nil, err
	}
	return &openAIStream{provider: p.name, body: resp.Body, events: sse.NewReader(resp.Body)}, nil
}

func (p *OpenAI) do(ctx context.Context, req *api.ChatRequest, model string) (*http.Response, error) {
	body, err := req.RawWithModel(model)
	if err != nil {
		return nil, &Error{Provider: p.name, StatusCode: http.StatusBadRequest, Message: err.Error()}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Provider: p.name, Message: "build request", Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if req.Stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, &Error{Provider: p.name, Message: "request failed", Err: err}
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, errorFromResponse(p.name, resp)
	}
	return resp, nil
}

type openAIStream struct {
	provider string
	body     io.ReadCloser
	events   *sse.Reader
}

func (s *openAIStream) Recv() ([]byte, error) {
	for {
		ev, err := s.events.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF // upstream closed without [DONE]; treat as finished
			}
			return nil, &Error{Provider: s.provider, Message: "read stream", Err: err}
		}
		data := strings.TrimSpace(ev.Data)
		switch {
		case data == "":
			continue
		case data == "[DONE]":
			return nil, io.EOF
		case strings.HasPrefix(data, `{"error"`):
			var env struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal([]byte(data), &env)
			return nil, &Error{Provider: s.provider, Message: env.Error.Message}
		}
		return []byte(data), nil
	}
}

func (s *openAIStream) Close() error { return s.body.Close() }
