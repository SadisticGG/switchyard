// Package provider defines the upstream LLM provider abstraction and its adapters.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/config"
)

// Provider is an upstream LLM API. Every method returns data in the OpenAI format.
type Provider interface {
	Name() string
	// Complete runs a non-streaming completion against the given upstream model.
	Complete(ctx context.Context, req *api.ChatRequest, model string) (*Response, error)
	// Stream opens a streaming completion. Errors returned here happen before
	// any data was produced, so the caller may still try another provider.
	Stream(ctx context.Context, req *api.ChatRequest, model string) (Stream, error)
}

// Response is a completed, OpenAI-formatted chat completion.
type Response struct {
	Body  []byte
	Usage *api.Usage // nil if the provider did not report usage
}

// Stream yields OpenAI-formatted chunk JSON payloads.
type Stream interface {
	// Recv returns the next chunk, or io.EOF when the completion is finished.
	Recv() ([]byte, error)
	// Usage returns the token usage seen so far; complete once Recv returned io.EOF.
	// It is nil if the provider did not report usage.
	Usage() *api.Usage
	Close() error
}

// Pinger is implemented by providers that can be health-checked
// without spending tokens.
type Pinger interface {
	Ping(ctx context.Context) error
}

// ping GETs url and turns a failure into an *Error.
func ping(ctx context.Context, client *http.Client, provider, url string, header http.Header) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return &Error{Provider: provider, Message: "build request", Err: err}
	}
	req.Header = header
	resp, err := client.Do(req)
	if err != nil {
		return &Error{Provider: provider, Message: "health check failed", Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return errorFromResponse(provider, resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return nil
}

// Error is a failure reported by, or while talking to, a provider.
type Error struct {
	Provider   string
	StatusCode int // 0 for transport errors
	Message    string
	// Unsupported marks requests this provider cannot represent
	// (e.g. images for a text-only translator). Another provider may succeed.
	Unsupported bool
	Err         error
}

func (e *Error) Error() string {
	var sb strings.Builder
	sb.WriteString(e.Provider)
	if e.StatusCode != 0 {
		fmt.Fprintf(&sb, ": status %d", e.StatusCode)
	}
	if e.Message != "" {
		sb.WriteString(": ")
		sb.WriteString(e.Message)
	}
	if e.Err != nil {
		sb.WriteString(": ")
		sb.WriteString(e.Err.Error())
	}
	return sb.String()
}

func (e *Error) Unwrap() error { return e.Err }

// Retryable reports whether another provider may succeed where this one failed.
func (e *Error) Retryable() bool {
	switch {
	case e.Unsupported, e.StatusCode == 0:
		return true
	case e.StatusCode == http.StatusRequestTimeout, e.StatusCode == http.StatusTooManyRequests:
		return true
	default:
		return e.StatusCode >= 500
	}
}

// IsRetryable reports whether err is a retryable provider error.
func IsRetryable(err error) bool {
	var pe *Error
	return errors.As(err, &pe) && pe.Retryable()
}

// errorFromResponse builds an Error from a non-2xx upstream response.
// Both OpenAI and Anthropic use {"error": {"message": "..."}}.
func errorFromResponse(provider string, resp *http.Response) *Error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	msg := strings.TrimSpace(string(body))
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil && env.Error.Message != "" {
		msg = env.Error.Message
	}
	return &Error{Provider: provider, StatusCode: resp.StatusCode, Message: msg}
}

// New builds a provider from its configuration.
func New(cfg config.Provider) (Provider, error) {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ResponseHeaderTimeout: cfg.Timeout,
		MaxIdleConnsPerHost:   100,
		ForceAttemptHTTP2:     true,
	}
	// otelhttp adds a client span per upstream HTTP call and sends the W3C
	// traceparent header; it is a no-op while tracing is disabled.
	client := &http.Client{Transport: otelhttp.NewTransport(transport)}
	switch cfg.Type {
	case config.TypeOpenAI:
		return NewOpenAI(cfg.Name, cfg.BaseURL, cfg.APIKey, !cfg.DisableStreamUsage, client), nil
	case config.TypeAnthropic:
		return NewAnthropic(cfg.Name, cfg.BaseURL, cfg.APIKey, cfg.DefaultMaxTokens, client), nil
	case config.TypeMock:
		return NewMock(cfg.Name, cfg.Mock.Latency, cfg.Mock.FailStatus).
			WithChaos(cfg.Mock.Jitter, cfg.Mock.FailRate).
			WithOutage(cfg.Mock.Outage.Every, cfg.Mock.Outage.Duration), nil
	default:
		return nil, fmt.Errorf("unknown provider type %q", cfg.Type)
	}
}
