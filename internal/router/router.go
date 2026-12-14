// Package router resolves model names to provider targets and handles fallback.
package router

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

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

// Router maps public model names to ordered lists of targets.
type Router struct {
	aliases   map[string][]Target
	providers map[string]provider.Provider
	logger    *slog.Logger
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
	return try(ctx, r, req, func(t Target) (*provider.Response, error) {
		return t.Provider.Complete(ctx, req, t.Model)
	})
}

// Stream opens a streaming completion, falling back across targets.
// Fallback is only possible until the stream is open.
func (r *Router) Stream(ctx context.Context, req *api.ChatRequest) (provider.Stream, Target, error) {
	return try(ctx, r, req, func(t Target) (provider.Stream, error) {
		return t.Provider.Stream(ctx, req, t.Model)
	})
}

func try[T any](ctx context.Context, r *Router, req *api.ChatRequest, call func(Target) (T, error)) (T, Target, error) {
	var zero T
	targets, err := r.Resolve(req.Model)
	if err != nil {
		return zero, Target{}, err
	}

	var lastErr error
	for i, t := range targets {
		res, err := call(t)
		if err == nil {
			if i > 0 {
				r.logger.InfoContext(ctx, "served by fallback target",
					"model", req.Model, "provider", t.Provider.Name(), "upstream_model", t.Model, "attempt", i+1)
			}
			return res, t, nil
		}
		lastErr = err
		if ctx.Err() != nil || !provider.IsRetryable(err) {
			return zero, t, err
		}
		r.logger.WarnContext(ctx, "target failed",
			"model", req.Model, "provider", t.Provider.Name(), "upstream_model", t.Model,
			"attempt", i+1, "of", len(targets), "error", err)
	}
	return zero, Target{}, lastErr
}
