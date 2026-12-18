// Package router resolves model names to provider targets and decides, per
// request, which of them to call: in what order (routing strategy), whether a
// target may be called at all (circuit breaker, health checks), how often to
// retry it, and how long to wait for it.
package router

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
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

// ErrUnavailable is returned when every target of a model is short-circuited
// by an open breaker or a failed health check, so nothing was called.
var ErrUnavailable = errors.New("no available target")

// UnavailableError is ErrUnavailable with a hint for the Retry-After header.
type UnavailableError struct {
	Model      string
	RetryAfter time.Duration
}

func (e *UnavailableError) Error() string {
	return fmt.Sprintf("%v for model %q: every provider is failing", ErrUnavailable, e.Model)
}

// Is makes errors.Is(err, ErrUnavailable) match.
func (e *UnavailableError) Is(target error) bool { return target == ErrUnavailable }

// errAttemptTimeout is the cancel cause of an attempt that ran out of time.
var errAttemptTimeout = errors.New("attempt timed out")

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
	ObserveRetry(provider string)
	// ObserveSkip records a target passed over without a call;
	// reason is "circuit_open" or "unhealthy".
	ObserveSkip(provider, reason string)
	ObserveBreakerState(provider, model, state string)
	ObserveHealth(provider string, healthy bool)
}

// Router maps public model names to routes of targets.
type Router struct {
	routes    map[string]*route
	upstreams map[string]*upstream
	logger    *slog.Logger
	observer  Observer

	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	randIntN func(int) int

	mu       sync.Mutex
	breakers map[string]*Breaker // by "provider/model", shared by every route

	// direct holds the targets addressable as "provider/model" without an
	// alias. Read-only after New.
	direct map[string]*target
	// extra lists provider models that may be addressed directly besides the
	// aliases' targets. Read-only after New.
	extra []string
}

type upstream struct {
	p       provider.Provider
	breaker config.CircuitBreaker
	health  *health
}

type route struct {
	name     string
	strategy string
	retry    config.Retry
	targets  []*target
}

type target struct {
	up      *upstream
	model   string
	weight  int
	timeout time.Duration
	breaker *Breaker
	// latency of successful attempts, kept apart by mode: a completion's
	// attempt is the whole answer, a stream's only the time to open it.
	latency, streamOpen ewma
}

func (t *target) stats(stream bool) *ewma {
	if stream {
		return &t.streamOpen
	}
	return &t.latency
}

func (t *target) public() Target { return Target{Provider: t.up.p, Model: t.model} }

// Option customises a Router.
type Option func(*Router)

// WithProviderConfig applies the circuit breaker settings of each provider.
// Providers without an entry use the defaults.
func WithProviderConfig(providers []config.Provider) Option {
	return func(r *Router) {
		for _, pc := range providers {
			if up, ok := r.upstreams[pc.Name]; ok {
				up.breaker = pc.CircuitBreaker
			}
		}
	}
}

// WithDirectModels allows addressing these "provider/model" names directly, in
// addition to the models the aliases point at.
func WithDirectModels(names []string) Option {
	return func(r *Router) { r.extra = names }
}

// WithClock replaces time.Now and the backoff sleep, for tests.
func WithClock(now func() time.Time, sleep func(context.Context, time.Duration) error) Option {
	return func(r *Router) { r.now, r.sleep = now, sleep }
}

// WithRand replaces the random source used by the weighted strategy and backoff jitter.
func WithRand(intN func(int) int) Option {
	return func(r *Router) { r.randIntN = intN }
}

// WithObserver sets an observer for attempts and fallbacks and returns r.
func (r *Router) WithObserver(o Observer) *Router {
	r.observer = o
	return r
}

var defaultBreaker = config.CircuitBreaker{FailureThreshold: 5, OpenTimeout: 30 * time.Second, MaxOpenTimeout: 5 * time.Minute}

// New builds a router from model config and already constructed providers.
// Unset strategy, retry and weight fields get the same defaults as config.Load.
func New(models []config.Model, providers map[string]provider.Provider, logger *slog.Logger, opts ...Option) (*Router, error) {
	r := &Router{
		routes:    make(map[string]*route, len(models)),
		upstreams: make(map[string]*upstream, len(providers)),
		logger:    logger,
		now:       time.Now,
		sleep:     sleepCtx,
		randIntN:  rand.IntN,
		breakers:  map[string]*Breaker{},
		direct:    map[string]*target{},
	}
	for name, p := range providers {
		r.upstreams[name] = &upstream{p: p, breaker: defaultBreaker, health: newHealth()}
	}
	for _, o := range opts {
		o(r)
	}
	for _, m := range models {
		rt := &route{name: m.Name, strategy: m.Strategy, retry: m.Retry}
		if rt.strategy == "" {
			rt.strategy = config.StrategyFallback
		}
		rt.retry.MaxAttempts = max(rt.retry.MaxAttempts, 1)
		if rt.retry.InitialBackoff == 0 {
			rt.retry.InitialBackoff = 100 * time.Millisecond
		}
		rt.retry.MaxBackoff = max(rt.retry.MaxBackoff, rt.retry.InitialBackoff)
		for _, t := range m.Targets {
			up, ok := r.upstreams[t.Provider]
			if !ok {
				return nil, fmt.Errorf("model %q: unknown provider %q", m.Name, t.Provider)
			}
			rt.targets = append(rt.targets, &target{
				up: up, model: t.Model, weight: max(t.Weight, 1), timeout: t.Timeout,
				breaker: r.breaker(up, t.Model),
			})
		}
		r.routes[m.Name] = rt
		for _, t := range rt.targets {
			r.allowDirect(t.up, t.model)
		}
	}
	for _, name := range r.extra {
		if p, model, ok := strings.Cut(name, "/"); ok && model != "" && r.upstreams[p] != nil {
			r.allowDirect(r.upstreams[p], model)
		}
	}
	return r, nil
}

func (r *Router) allowDirect(up *upstream, model string) {
	name := up.p.Name() + "/" + model
	if r.direct[name] == nil {
		r.direct[name] = &target{up: up, model: model, weight: 1, breaker: r.breaker(up, model)}
	}
}

// breaker returns the breaker of a provider model, creating it on first use.
// Two aliases sharing a provider model share its breaker.
func (r *Router) breaker(up *upstream, model string) *Breaker {
	key := up.p.Name() + "/" + model
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok := r.breakers[key]; ok {
		return b
	}
	b := NewBreaker(up.breaker, r.now)
	b.onChange = func(from, to BreakerState) {
		r.logger.Warn("circuit breaker state changed",
			"provider", up.p.Name(), "upstream_model", model, "from", from.String(), "to", to.String())
		if r.observer != nil {
			r.observer.ObserveBreakerState(up.p.Name(), model, to.String())
		}
	}
	r.breakers[key] = b
	return b
}

// lookup returns the route for a model name. Besides configured aliases,
// "provider/model" addresses a provider's model directly, as a one-target
// route. Only configured models qualify: an arbitrary name could be a model
// without a price, which budgets cannot see, and each new name would leave a
// breaker in memory for good.
func (r *Router) lookup(model string) (*route, error) {
	if rt, ok := r.routes[model]; ok {
		return rt, nil
	}
	if t, ok := r.direct[model]; ok {
		return &route{name: model, strategy: config.StrategyFallback, retry: config.Retry{MaxAttempts: 1}, targets: []*target{t}}, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownModel, model)
}

// Resolve returns the targets for a model name in configured order.
func (r *Router) Resolve(model string) ([]Target, error) {
	rt, err := r.lookup(model)
	if err != nil {
		return nil, err
	}
	out := make([]Target, len(rt.targets))
	for i, t := range rt.targets {
		out[i] = t.public()
	}
	return out, nil
}

// Models returns the configured aliases, sorted.
func (r *Router) Models() []string {
	names := make([]string, 0, len(r.routes))
	for name := range r.routes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Complete runs a non-streaming completion. A target's timeout bounds the
// whole response.
func (r *Router) Complete(ctx context.Context, req *api.ChatRequest) (*provider.Response, Target, error) {
	return try(ctx, r, req, func(ctx context.Context, t *target, span trace.Span) (*provider.Response, error) {
		if t.timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeoutCause(ctx, t.timeout, errAttemptTimeout)
			defer cancel()
		}
		resp, err := t.up.p.Complete(ctx, req, t.model)
		if err != nil {
			return nil, timeoutError(ctx, t, err)
		}
		setUsage(span, resp.Usage)
		span.End()
		return resp, nil
	})
}

// Stream opens a streaming completion. Fallback is only possible until the
// stream is open, so a target's timeout bounds opening it (the response
// headers), not the whole stream.
func (r *Router) Stream(ctx context.Context, req *api.ChatRequest) (provider.Stream, Target, error) {
	return try(ctx, r, req, func(parent context.Context, t *target, span trace.Span) (provider.Stream, error) {
		ctx, cancel := context.WithCancelCause(parent)
		var timer *time.Timer
		if t.timeout > 0 {
			timer = time.AfterFunc(t.timeout, func() { cancel(errAttemptTimeout) })
		}
		s, err := t.up.p.Stream(ctx, req, t.model)
		if timer != nil && !timer.Stop() && err == nil {
			// Opened just as the timer fired: the stream's context is gone.
			_ = s.Close()
			err = context.Cause(ctx)
		}
		if err != nil {
			err = timeoutError(ctx, t, err)
			cancel(nil)
			return nil, err
		}
		// The attempt span stays open until the stream is closed.
		return &tracedStream{Stream: s, span: span, parent: parent, breaker: t.breaker, cancel: func() { cancel(nil) }}, nil
	})
}

// timeoutError turns the failure of an attempt that ran out of time into a
// transport-level provider error, which is retryable and counts against the breaker.
func timeoutError(ctx context.Context, t *target, err error) error {
	if errors.Is(context.Cause(ctx), errAttemptTimeout) {
		return &provider.Error{Provider: t.up.p.Name(), Message: fmt.Sprintf("no response within %s", t.timeout), Err: errAttemptTimeout}
	}
	return err
}

// outcome classifies an attempt's error.
type outcome struct {
	breaker   bool // says the provider is unwell: counts against its breaker
	retrySame bool // worth another attempt on the same target
	fallback  bool // worth trying the next target
}

func classify(err error) outcome {
	var pe *provider.Error
	if !errors.As(err, &pe) {
		return outcome{}
	}
	switch {
	case pe.Unsupported:
		return outcome{fallback: true}
	case pe.StatusCode == http.StatusTooManyRequests:
		// "Slow down": hammering the same target again makes it worse.
		return outcome{breaker: true, fallback: true}
	case pe.Retryable():
		return outcome{breaker: true, retrySame: true, fallback: true}
	default:
		return outcome{}
	}
}

// try calls the route's targets in strategy order, skipping those whose
// breaker is open or whose health check failed, retrying transient failures
// on the same target, and falling back to the next one. Each call gets its own
// span: on error, try ends it; on success, the call owns it and must end it.
func try[T any](ctx context.Context, r *Router, req *api.ChatRequest, call func(context.Context, *target, trace.Span) (T, error)) (T, Target, error) {
	var zero T
	rt, err := r.lookup(req.Model)
	if err != nil {
		return zero, Target{}, err
	}

	targets := r.order(rt, req.Stream)
	// Health checks can be wrong too: if they rule out every target, ignore
	// them rather than refuse all traffic (Envoy calls this panic mode).
	ignoreHealth := true
	for _, t := range targets {
		if t.up.health.ok() {
			ignoreHealth = false
			break
		}
	}

	var lastErr error
	var lastTarget Target
	attempt := 0
	for i, t := range targets {
		name := t.up.p.Name()
		for try := 1; try <= rt.retry.MaxAttempts; try++ {
			if !ignoreHealth && !t.up.health.ok() {
				r.skip(ctx, rt, t, "unhealthy")
				break
			}
			if !t.breaker.Allow() {
				r.skip(ctx, rt, t, "circuit_open")
				break
			}
			if try > 1 {
				if r.observer != nil {
					r.observer.ObserveRetry(name)
				}
				if err := r.sleep(ctx, r.backoff(rt.retry, try-1)); err != nil {
					t.breaker.Release()
					return zero, t.public(), lastErr
				}
			}
			attempt++
			attemptCtx, span := tracer.Start(ctx, "chat "+t.model,
				trace.WithSpanKind(trace.SpanKindClient),
				trace.WithAttributes(
					attribute.String("gen_ai.operation.name", "chat"),
					attribute.String("gen_ai.provider.name", name),
					attribute.String("gen_ai.request.model", t.model),
					attribute.String("switchyard.model_alias", req.Model),
					attribute.String("switchyard.strategy", rt.strategy),
					attribute.Int("switchyard.attempt", attempt),
					attribute.Int("switchyard.target_attempt", try),
					attribute.Bool("switchyard.stream", req.Stream),
				))

			start := r.now()
			res, err := call(attemptCtx, t, span)
			elapsed := r.now().Sub(start)
			if r.observer != nil {
				r.observer.ObserveAttempt(name, elapsed, err)
			}
			if err == nil {
				t.breaker.Success()
				t.stats(req.Stream).add(elapsed, r.now())
				if attempt > 1 {
					r.logger.InfoContext(ctx, "served after failed attempts",
						"model", req.Model, "provider", name, "upstream_model", t.model, "attempt", attempt)
				}
				return res, t.public(), nil
			}

			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			span.End()
			lastErr, lastTarget = err, t.public()

			if ctx.Err() != nil {
				t.breaker.Release() // the client left; that says nothing about the provider
				return zero, lastTarget, err
			}
			o := classify(err)
			if o.breaker {
				t.breaker.Failure()
			} else {
				t.breaker.Release()
			}
			if !o.fallback {
				return zero, lastTarget, err
			}
			r.logger.WarnContext(ctx, "target failed",
				"model", req.Model, "provider", name, "upstream_model", t.model,
				"target", i+1, "of", len(targets), "try", try, "of", rt.retry.MaxAttempts, "error", err)
			if !o.retrySame {
				break
			}
		}
		if i < len(targets)-1 && r.observer != nil && lastTarget.Provider == t.up.p && lastTarget.Model == t.model {
			r.observer.ObserveFallback(req.Model, name)
		}
	}

	if lastErr == nil {
		// Nothing was called: every target is short-circuited.
		return zero, Target{}, &UnavailableError{Model: req.Model, RetryAfter: r.retryAfter(targets)}
	}
	return zero, lastTarget, lastErr
}

func (r *Router) skip(ctx context.Context, rt *route, t *target, reason string) {
	if r.observer != nil {
		r.observer.ObserveSkip(t.up.p.Name(), reason)
	}
	r.logger.DebugContext(ctx, "target skipped", "model", rt.name, "provider", t.up.p.Name(), "upstream_model", t.model, "reason", reason)
}

// retryAfter is the soonest an open breaker of the targets lets a probe through.
func (r *Router) retryAfter(targets []*target) time.Duration {
	soonest := time.Duration(0)
	for _, t := range targets {
		if d := t.breaker.RetryAfter(); d > 0 && (soonest == 0 || d < soonest) {
			soonest = d
		}
	}
	if soonest == 0 {
		soonest = 5 * time.Second // unhealthy: about one health check interval
	}
	return soonest
}

// backoff is exponential with full jitter: uniform in [0, min(max, initial·2^(n-1))].
// Jitter keeps clients that failed together from retrying together.
func (r *Router) backoff(cfg config.Retry, n int) time.Duration {
	ceiling := cfg.InitialBackoff << min(n-1, 30)
	if ceiling <= 0 || ceiling > cfg.MaxBackoff {
		ceiling = cfg.MaxBackoff
	}
	if ceiling <= 0 {
		return 0
	}
	return time.Duration(r.randIntN(int(ceiling) + 1))
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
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

// tracedStream ends the attempt span when the stream is closed, recording
// mid-stream errors (which also count against the target's breaker) and the
// final token usage.
type tracedStream struct {
	provider.Stream
	span    trace.Span
	parent  context.Context
	breaker *Breaker
	cancel  func()
	once    sync.Once
}

func (s *tracedStream) Recv() ([]byte, error) {
	b, err := s.Stream.Recv()
	if err != nil && !errors.Is(err, io.EOF) {
		s.span.RecordError(err)
		s.span.SetStatus(codes.Error, err.Error())
		if s.parent.Err() == nil {
			s.breaker.Failure()
		}
	}
	return b, err
}

func (s *tracedStream) Close() error {
	err := s.Stream.Close()
	s.once.Do(func() {
		setUsage(s.span, s.Usage())
		s.span.End()
		s.cancel()
	})
	return err
}
