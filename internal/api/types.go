// Package api defines the OpenAI-compatible wire format the gateway speaks.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// ChatRequest is the part of an OpenAI Chat Completions request the gateway
// understands. Raw keeps the original body so OpenAI-compatible providers
// receive every field (tools, response_format, ...) untouched.
type ChatRequest struct {
	Model               string         `json:"model"`
	Messages            []Message      `json:"messages"`
	Stream              bool           `json:"stream,omitempty"`
	Temperature         *float64       `json:"temperature,omitempty"`
	TopP                *float64       `json:"top_p,omitempty"`
	MaxTokens           *int           `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int           `json:"max_completion_tokens,omitempty"`
	Stop                Stop           `json:"stop,omitempty"`
	StreamOptions       *StreamOptions `json:"stream_options,omitempty"`

	Raw json.RawMessage `json:"-"`
}

// StreamOptions controls extra data in streaming responses.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// WantsUsage reports whether the client asked for a usage chunk in the stream.
func (r *ChatRequest) WantsUsage() bool {
	return r.StreamOptions != nil && r.StreamOptions.IncludeUsage
}

// ParseChatRequest decodes and validates a request body.
func ParseChatRequest(body []byte) (*ChatRequest, error) {
	var r ChatRequest
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	if r.Model == "" {
		return nil, errors.New(`field "model" is required`)
	}
	if len(r.Messages) == 0 {
		return nil, errors.New(`field "messages" must not be empty`)
	}
	if len(r.Model) > maxModelLen || strings.ContainsFunc(r.Model, unicode.IsControl) {
		return nil, fmt.Errorf(`field "model" must be at most %d bytes without control characters`, maxModelLen)
	}
	if err := rejectAmbiguousFields(body); err != nil {
		return nil, err
	}
	r.Raw = body
	return &r, nil
}

const maxModelLen = 256

// The fields the gateway acts on, in their exact spelling.
var knownFields = []string{
	"model", "messages", "stream", "temperature", "top_p",
	"max_tokens", "max_completion_tokens", "stop", "stream_options",
}

// rejectAmbiguousFields refuses other spellings of the fields above.
// encoding/json matches names case-insensitively, most upstreams don't: with
// {"stream":true,"Stream":false} the gateway would see a plain request and the
// provider a streamed one, whose usage would then go unnoticed and unbilled.
func rejectAmbiguousFields(body []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	for name := range fields {
		for _, known := range knownFields {
			if name != known && strings.EqualFold(name, known) {
				return fmt.Errorf("unknown field %q: did you mean %q?", name, known)
			}
		}
	}
	return nil
}

// UpstreamBody returns the original request body with "model" replaced.
// If includeUsage is set and the request streams, stream_options.include_usage
// is forced on so the gateway can account for tokens.
func (r *ChatRequest) UpstreamBody(model string, includeUsage bool) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(r.Raw, &fields); err != nil {
		return nil, fmt.Errorf("re-encode request: %w", err)
	}
	m, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	fields["model"] = m
	// Send the value the gateway acted on, whatever the raw body repeats.
	if _, ok := fields["stream"]; ok || r.Stream {
		fields["stream"] = json.RawMessage(strconv.FormatBool(r.Stream))
	}

	if r.Stream && includeUsage {
		opts := map[string]json.RawMessage{}
		if raw, ok := fields["stream_options"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &opts); err != nil {
				return nil, fmt.Errorf("stream_options: %w", err)
			}
		}
		opts["include_usage"] = json.RawMessage("true")
		if fields["stream_options"], err = json.Marshal(opts); err != nil {
			return nil, err
		}
	}
	return json.Marshal(fields)
}

// Stop accepts both "stop": "x" and "stop": ["x", "y"].
type Stop []string

// UnmarshalJSON implements json.Unmarshaler.
func (s *Stop) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*s = nil
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*s = Stop{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New(`"stop" must be a string or an array of strings`)
	}
	*s = many
	return nil
}

// Message is one chat message. Content is kept raw because OpenAI allows
// either a string or an array of typed parts.
type Message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content,omitempty"`
	Name    string          `json:"name,omitempty"`
}

// Text returns the content as plain text. Only "text" parts are supported.
func (m Message) Text() (string, error) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return "", errors.New("content must be a string or an array of parts")
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type != "text" {
			return "", fmt.Errorf("content part type %q is not supported", p.Type)
		}
		sb.WriteString(p.Text)
	}
	return sb.String(), nil
}

// ChatResponse is a non-streaming completion.
type ChatResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   *Usage   `json:"usage,omitempty"`
}

// Choice is one completion alternative.
type Choice struct {
	Index        int             `json:"index"`
	Message      ResponseMessage `json:"message"`
	FinishReason string          `json:"finish_reason"`
}

// ResponseMessage is the assistant message in a completion.
type ResponseMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Usage reports token counts.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ChatChunk is one event of a streaming completion.
type ChatChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []ChunkChoice `json:"choices"`
	Usage   *Usage        `json:"usage,omitempty"`
}

// ChunkChoice is the per-choice part of a chunk.
type ChunkChoice struct {
	Index        int     `json:"index"`
	Delta        Delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

// Delta is the incremental content of a chunk.
type Delta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

// ErrorResponse is the OpenAI error envelope.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody describes an error.
type ErrorBody struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

// ModelList is the response of GET /v1/models.
type ModelList struct {
	Object string      `json:"object"`
	Data   []ModelInfo `json:"data"`
}

// ModelInfo describes one model alias.
type ModelInfo struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
}
