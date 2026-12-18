package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/sse"
)

const anthropicVersion = "2023-06-01"

// Anthropic translates OpenAI-format requests to the Anthropic Messages API
// and translates responses (including streams) back.
type Anthropic struct {
	name             string
	baseURL          string
	apiKey           string
	defaultMaxTokens int
	client           *http.Client
	now              func() time.Time
}

// NewAnthropic returns an Anthropic provider.
func NewAnthropic(name, baseURL, apiKey string, defaultMaxTokens int, client *http.Client) *Anthropic {
	return &Anthropic{
		name:             name,
		baseURL:          strings.TrimRight(baseURL, "/"),
		apiKey:           apiKey,
		defaultMaxTokens: defaultMaxTokens,
		client:           client,
		now:              time.Now,
	}
}

// Name implements Provider.
func (p *Anthropic) Name() string { return p.name }

type anthropicRequest struct {
	Model         string             `json:"model"`
	System        string             `json:"system,omitempty"`
	Messages      []anthropicMessage `json:"messages"`
	MaxTokens     int                `json:"max_tokens"`
	Temperature   *float64           `json:"temperature,omitempty"`
	TopP          *float64           `json:"top_p,omitempty"`
	StopSequences []string           `json:"stop_sequences,omitempty"`
	Stream        bool               `json:"stream,omitempty"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// translateRequest converts an OpenAI request to the Anthropic format.
func (p *Anthropic) translateRequest(req *api.ChatRequest, model string) (*anthropicRequest, error) {
	out := &anthropicRequest{
		Model:         model,
		MaxTokens:     p.defaultMaxTokens,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		StopSequences: req.Stop,
		Stream:        req.Stream,
	}
	switch {
	case req.MaxCompletionTokens != nil:
		out.MaxTokens = *req.MaxCompletionTokens
	case req.MaxTokens != nil:
		out.MaxTokens = *req.MaxTokens
	}
	if out.Temperature != nil && *out.Temperature > 1 { // OpenAI allows 0..2, Anthropic 0..1
		one := 1.0
		out.Temperature = &one
	}

	unsupported := func(format string, args ...any) error {
		return &Error{Provider: p.name, StatusCode: http.StatusBadRequest, Unsupported: true, Message: fmt.Sprintf(format, args...)}
	}

	var system []string
	for i, m := range req.Messages {
		text, err := m.Text()
		if err != nil {
			return nil, unsupported("messages[%d]: %v", i, err)
		}
		switch m.Role {
		case "system", "developer":
			system = append(system, text)
		case "user", "assistant":
			out.Messages = append(out.Messages, anthropicMessage{Role: m.Role, Content: text})
		default:
			return nil, unsupported("messages[%d]: role %q is not supported", i, m.Role)
		}
	}
	if len(out.Messages) == 0 {
		return nil, unsupported("at least one user or assistant message is required")
	}
	out.System = strings.Join(system, "\n\n")
	return out, nil
}

// Complete implements Provider.
func (p *Anthropic) Complete(ctx context.Context, req *api.ChatRequest, model string) (*Response, error) {
	resp, err := p.do(ctx, req, model)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var ar anthropicResponse
	if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
		return nil, &Error{Provider: p.name, Message: "decode response", Err: err}
	}

	var text strings.Builder
	for _, c := range ar.Content {
		if c.Type == "text" {
			text.WriteString(c.Text)
		}
	}
	out := api.ChatResponse{
		ID:      ar.ID,
		Object:  "chat.completion",
		Created: p.now().Unix(),
		Model:   ar.Model,
		Choices: []api.Choice{{
			Message:      api.ResponseMessage{Role: "assistant", Content: text.String()},
			FinishReason: finishReason(ar.StopReason),
		}},
		Usage: &api.Usage{
			PromptTokens:     ar.Usage.InputTokens,
			CompletionTokens: ar.Usage.OutputTokens,
			TotalTokens:      ar.Usage.InputTokens + ar.Usage.OutputTokens,
		},
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &Response{Body: body, Usage: out.Usage}, nil
}

// Stream implements Provider.
func (p *Anthropic) Stream(ctx context.Context, req *api.ChatRequest, model string) (Stream, error) {
	resp, err := p.do(ctx, req, model) //nolint:bodyclose // the stream owns the body and closes it in Close
	if err != nil {
		return nil, err
	}
	return &anthropicStream{
		provider:     p.name,
		body:         resp.Body,
		events:       sse.NewReader(resp.Body),
		created:      p.now().Unix(),
		model:        model,
		includeUsage: req.WantsUsage(),
	}, nil
}

// Ping implements Pinger with GET /v1/models, which costs no tokens.
func (p *Anthropic) Ping(ctx context.Context) error {
	h := http.Header{}
	h.Set("anthropic-version", anthropicVersion)
	h.Set("x-api-key", p.apiKey)
	return ping(ctx, p.client, p.name, p.baseURL+"/v1/models", h)
}

func (p *Anthropic) do(ctx context.Context, req *api.ChatRequest, model string) (*http.Response, error) {
	ar, err := p.translateRequest(req, model)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(ar)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Provider: p.name, Message: "build request", Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", anthropicVersion)
	httpReq.Header.Set("x-api-key", p.apiKey)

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

// finishReason maps Anthropic stop reasons to OpenAI finish reasons.
func finishReason(stop string) string {
	switch stop {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default: // end_turn, stop_sequence
		return "stop"
	}
}

// anthropicStream converts Anthropic stream events into OpenAI chunks:
//
//	message_start       → chunk with delta.role = "assistant"
//	content_block_delta → chunk with delta.content
//	message_delta       → chunk with finish_reason (and usage, if the client asked)
//	message_stop        → io.EOF
type anthropicStream struct {
	provider     string
	body         io.ReadCloser
	events       *sse.Reader
	id           string
	model        string
	created      int64
	done         bool
	includeUsage bool
	usage        *api.Usage
}

func (s *anthropicStream) Usage() *api.Usage { return s.usage }

func (s *anthropicStream) setUsage(input, output int) {
	if s.usage == nil {
		s.usage = &api.Usage{}
	}
	if input > 0 {
		s.usage.PromptTokens = input
	}
	if output > 0 {
		s.usage.CompletionTokens = output
	}
	s.usage.TotalTokens = s.usage.PromptTokens + s.usage.CompletionTokens
}

func (s *anthropicStream) Recv() ([]byte, error) {
	for {
		if s.done {
			return nil, io.EOF
		}
		ev, err := s.events.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF // Anthropic always ends with message_stop
			}
			return nil, &Error{Provider: s.provider, Message: "read stream", Err: err}
		}

		switch ev.Name {
		case "message_start":
			var p struct {
				Message struct {
					ID    string `json:"id"`
					Model string `json:"model"`
					Usage struct {
						InputTokens int `json:"input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &p); err != nil {
				return nil, s.decodeErr(err)
			}
			s.id = p.Message.ID
			if p.Message.Model != "" {
				s.model = p.Message.Model
			}
			s.setUsage(p.Message.Usage.InputTokens, 0)
			return s.chunk(api.Delta{Role: "assistant"}, nil, nil)

		case "content_block_delta":
			var p struct {
				Delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &p); err != nil {
				return nil, s.decodeErr(err)
			}
			if p.Delta.Type != "text_delta" {
				continue
			}
			return s.chunk(api.Delta{Content: p.Delta.Text}, nil, nil)

		case "message_delta":
			var p struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Usage struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &p); err != nil {
				return nil, s.decodeErr(err)
			}
			s.setUsage(p.Usage.InputTokens, p.Usage.OutputTokens)
			fr := finishReason(p.Delta.StopReason)
			var usage *api.Usage
			if s.includeUsage {
				usage = s.usage
			}
			return s.chunk(api.Delta{}, &fr, usage)

		case "message_stop":
			s.done = true
			return nil, io.EOF

		case "error":
			var p struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal([]byte(ev.Data), &p)
			return nil, &Error{Provider: s.provider, Message: p.Error.Message}
		}
		// ping, content_block_start, content_block_stop: nothing to forward
	}
}

func (s *anthropicStream) chunk(delta api.Delta, finish *string, usage *api.Usage) ([]byte, error) {
	return json.Marshal(api.ChatChunk{
		ID:      s.id,
		Object:  "chat.completion.chunk",
		Created: s.created,
		Model:   s.model,
		Choices: []api.ChunkChoice{{Delta: delta, FinishReason: finish}},
		Usage:   usage,
	})
}

func (s *anthropicStream) decodeErr(err error) error {
	return &Error{Provider: s.provider, Message: "decode stream event", Err: err}
}

func (s *anthropicStream) Close() error { return s.body.Close() }
