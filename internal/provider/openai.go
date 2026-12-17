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
	name        string
	baseURL     string
	apiKey      string
	streamUsage bool
	client      *http.Client
}

// NewOpenAI returns an OpenAI-compatible provider. With streamUsage set the
// gateway asks the upstream to append a usage chunk to every stream, and hides
// that chunk from clients that did not ask for it themselves.
func NewOpenAI(name, baseURL, apiKey string, streamUsage bool, client *http.Client) *OpenAI {
	return &OpenAI{name: name, baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, streamUsage: streamUsage, client: client}
}

// Name implements Provider.
func (p *OpenAI) Name() string { return p.name }

// Complete implements Provider.
func (p *OpenAI) Complete(ctx context.Context, req *api.ChatRequest, model string) (*Response, error) {
	resp, err := p.do(ctx, req, model)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &Error{Provider: p.name, Message: "read response", Err: err}
	}
	var meta struct {
		Usage *api.Usage `json:"usage"`
	}
	_ = json.Unmarshal(body, &meta) // usage is optional; the body is passed through regardless
	return &Response{Body: body, Usage: meta.Usage}, nil
}

// Stream implements Provider.
func (p *OpenAI) Stream(ctx context.Context, req *api.ChatRequest, model string) (Stream, error) {
	resp, err := p.do(ctx, req, model) //nolint:bodyclose // the stream owns the body and closes it in Close
	if err != nil {
		return nil, err
	}
	return &openAIStream{
		provider:  p.name,
		body:      resp.Body,
		events:    sse.NewReader(resp.Body),
		hideUsage: p.streamUsage && !req.WantsUsage(),
	}, nil
}

// Ping implements Pinger with GET /models, which costs no tokens.
func (p *OpenAI) Ping(ctx context.Context) error {
	h := http.Header{}
	if p.apiKey != "" {
		h.Set("Authorization", "Bearer "+p.apiKey)
	}
	return ping(ctx, p.client, p.name, p.baseURL+"/models", h)
}

func (p *OpenAI) do(ctx context.Context, req *api.ChatRequest, model string) (*http.Response, error) {
	body, err := req.UpstreamBody(model, p.streamUsage)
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
		defer func() { _ = resp.Body.Close() }()
		return nil, errorFromResponse(p.name, resp)
	}
	return resp, nil
}

type openAIStream struct {
	provider  string
	body      io.ReadCloser
	events    *sse.Reader
	hideUsage bool // drop the usage-only chunk the client did not ask for
	usage     *api.Usage
}

func (s *openAIStream) Usage() *api.Usage { return s.usage }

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

		var meta struct {
			Choices []json.RawMessage `json:"choices"`
			Usage   *api.Usage        `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &meta) == nil && meta.Usage != nil {
			s.usage = meta.Usage
			if len(meta.Choices) == 0 && s.hideUsage {
				continue
			}
		}
		return []byte(data), nil
	}
}

func (s *openAIStream) Close() error { return s.body.Close() }
