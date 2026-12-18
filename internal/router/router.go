// Package router resolves model names to provider targets and handles fallback.
package router

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/provider"
)

// ErrUnknownModel is returned when a model name matches no alias or provider.
var ErrUnknownModel = errors.New("unknown model")

// Target is a concrete provider + upstream model pair.
type Target struct {
	Provider provider.Provider
	Model    string
}

var tracer = otel.Tracer("github.com/SadisticGG/switchyard/internal/router")

// Observer receives routing events. *telemetry.Metrics implements it.
type Observer interface {
	ObserveAttempt(provider string, d time.Duration, err error)
	ObserveFallback(model, fromProvider string)
}

// Router maps public model names to ordered lists of targets.
type Router struct {
	aliases   map[string][]Target
	providers map[string]provider.Provider
	logger    *slog.Logger
	observer  Observer
}

// WithObserver sets an observer for attempts and fallbacks and returns r.
func (r *Router) WithObserver(o Observer) *Router {
	r.observer = o
	return r
}

// New builds a router from model config and already constructed providers.
func New(models []config.Model, providers map[string]provider.Provider, logger *slog.Logger) (*Router, error) {
	r := &Router{
		aliases:   make(map[string][]Target, len(models)),
		providers: providers,
		logger:    logger,
	}
	for _, m := range models {
		targets := make([]Target, 0, len(m.Targets))
		for _, t := range m.Targets {
			p, ok := providers[t.Provider]
			if !ok {
				return nil, fmt.Errorf("model %q: unknown provider %q", m.Name, t.Provider)
			}
			targets = append(targets, Target{Provider: p, Model: t.Model})
		}
		r.aliases[m.Name] = targets
	}
	return r, nil
}

// Resolve returns the targets for a model name. Besides configured aliases,
// "provider/model" addresses a provider's model directly.
func (r *Router) Resolve(model string) ([]Target, error) {
	if targets, ok := r.aliases[model]; ok {
		return targets, nil
	}
	if name, upstream, ok := strings.Cut(model, "/"); ok && upstream != "" {
		if p, ok := r.providers[name]; ok {
			return []Target{{Provider: p, Model: upstream}}, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownModel, model)
}

// Models returns the configured aliases, sorted.
func (r *Router) Models() []string {
	names := make([]string, 0, len(r.aliases))
	for name := range r.aliases {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Complete runs a non-streaming completion, falling back across targets.
func (r *Router) Complete(ctx context.Context, req *api.ChatRequest) (*provider.Response, Target, error) {
	return try(ctx, r, req, func(ctx context.Context, t Target, span trace.Span) (*provider.Response, error) {
		resp, err := t.Provider.Complete(ctx, req, t.Model)
		if err == nil {
			setUsage(span, resp.Usage)
			span.End()
		}
		return resp, err
	})
}

// Stream opens a streaming completion, falling back across targets.
// Fallback is only possible until the stream is open.
func (r *Router) Stream(ctx context.Context, req *api.ChatRequest) (provider.Stream, Target, error) {
	return try(ctx, r, req, func(ctx context.Context, t Target, span trace.Span) (provider.Stream, error) {
		s, err := t.Provider.Stream(ctx, req, t.Model)
		if err != nil {
			return nil, err
		}
		// The attempt span stays open until the stream is closed.
		return &tracedStream{Stream: s, span: span}, nil
	})
}

// try calls targets in order. Each call gets its own span: on error, try ends
// it; on success, the call owns it and must end it.
func try[T any](ctx context.Context, r *Router, req *api.ChatRequest, call func(context.Context, Target, trace.Span) (T, error)) (T, Target, error) {
	var zero T
	targets, err := r.Resolve(req.Model)
	if err != nil {
		return zero, Target{}, err
	}

	var lastErr error
	for i, t := range targets {
		attemptCtx, span := tracer.Start(ctx, "chat "+t.Model,
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(
				attribute.String("gen_ai.operation.name", "chat"),
				attribute.String("gen_ai.provider.name", t.Provider.Name()),
				attribute.String("gen_ai.request.model", t.Model),
				attribute.String("switchyard.model_alias", req.Model),
				attribute.Int("switchyard.attempt", i+1),
				attribute.Bool("switchyard.stream", req.Stream),
			))

		start := time.Now()
		res, err := call(attemptCtx, t, span)
		if r.observer != nil {
			r.observer.ObserveAttempt(t.Provider.Name(), time.Since(start), err)
		}
		if err == nil {
			if i > 0 {
				r.logger.InfoContext(ctx, "served by fallback target",
					"model", req.Model, "provider", t.Provider.Name(), "upstream_model", t.Model, "attempt", i+1)
			}
			return res, t, nil
		}

		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.End()
		lastErr = err
		if ctx.Err() != nil || !provider.IsRetryable(err) {
			return zero, t, err
		}
		if i < len(targets)-1 && r.observer != nil {
			r.observer.ObserveFallback(req.Model, t.Provider.Name())
		}
		r.logger.WarnContext(ctx, "target failed",
			"model", req.Model, "provider", t.Provider.Name(), "upstream_model", t.Model,
			"attempt", i+1, "of", len(targets), "error", err)
	}
	return zero, Target{}, lastErr
}

func setUsage(span trace.Span, u *api.Usage) {
	if u == nil {
		return
	}
	span.SetAttributes(
		attribute.Int("gen_ai.usage.input_tokens", u.PromptTokens),
		attribute.Int("gen_ai.usage.output_tokens", u.CompletionTokens),
	)
}

// tracedStream ends the attempt span when the stream is closed,
// recording mid-stream errors and the final token usage.
type tracedStream struct {
	provider.Stream
	span trace.Span
	once sync.Once
}

func (s *tracedStream) Recv() ([]byte, error) {
	b, err := s.Stream.Recv()
	if err != nil && !errors.Is(err, io.EOF) {
		s.span.RecordError(err)
		s.span.SetStatus(codes.Error, err.Error())
	}
	return b, err
}

func (s *tracedStream) Close() error {
	err := s.Stream.Close()
	s.once.Do(func() {
		setUsage(s.span, s.Stream.Usage())
		s.span.End()
	})
	return err
}
