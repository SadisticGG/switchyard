package router

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/provider"
)

// fakeProvider fails with err (if set) and records calls. When fn is set it
// decides instead, given the 1-based call number.
type fakeProvider struct {
	name  string
	err   error
	fn    func(ctx context.Context, call int) error
	calls []string
}

func (f *fakeProvider) Name() string { return f.name }

func (f *fakeProvider) call(ctx context.Context, model string) error {
	f.calls = append(f.calls, model)
	if f.fn != nil {
		return f.fn(ctx, len(f.calls))
	}
	return f.err
}

func (f *fakeProvider) Complete(ctx context.Context, _ *api.ChatRequest, model string) (*provider.Response, error) {
	if err := f.call(ctx, model); err != nil {
		return nil, err
	}
	return &provider.Response{Body: []byte(f.name)}, nil
}

func (f *fakeProvider) Stream(ctx context.Context, _ *api.ChatRequest, model string) (provider.Stream, error) {
	if err := f.call(ctx, model); err != nil {
		return nil, err
	}
	return nil, nil
}

func newRouter(t *testing.T, ps ...*fakeProvider) *Router {
	t.Helper()
	providers := map[string]provider.Provider{}
	var targets []config.Target
	for _, p := range ps {
		providers[p.name] = p
		targets = append(targets, config.Target{Provider: p.name, Model: p.name + "-model"})
	}
	r, err := New([]config.Model{{Name: "alias", Targets: targets}}, providers, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func req(model string) *api.ChatRequest { return &api.ChatRequest{Model: model} }

func TestFallbackOnRetryableError(t *testing.T) {
	a := &fakeProvider{name: "a", err: &provider.Error{Provider: "a", StatusCode: http.StatusServiceUnavailable}}
	b := &fakeProvider{name: "b", err: &provider.Error{Provider: "b", StatusCode: http.StatusTooManyRequests}}
	c := &fakeProvider{name: "c"}
	r := newRouter(t, a, b, c)

	resp, target, err := r.Complete(context.Background(), req("alias"))
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "c" || target.Provider.Name() != "c" || target.Model != "c-model" {
		t.Errorf("served by %s/%s", target.Provider.Name(), target.Model)
	}
	if len(a.calls) != 1 || len(b.calls) != 1 || len(c.calls) != 1 {
		t.Errorf("calls a=%v b=%v c=%v", a.calls, b.calls, c.calls)
	}
}

func TestNoFallbackOnClientError(t *testing.T) {
	a := &fakeProvider{name: "a", err: &provider.Error{Provider: "a", StatusCode: http.StatusBadRequest}}
	b := &fakeProvider{name: "b"}
	r := newRouter(t, a, b)

	_, _, err := r.Complete(context.Background(), req("alias"))
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
	if len(b.calls) != 0 {
		t.Error("fallback target must not be called for a 400")
	}
}

func TestAllTargetsFailReturnsLastError(t *testing.T) {
	a := &fakeProvider{name: "a", err: &provider.Error{Provider: "a", StatusCode: 500}}
	b := &fakeProvider{name: "b", err: &provider.Error{Provider: "b", StatusCode: 502}}
	r := newRouter(t, a, b)

	_, _, err := r.Stream(context.Background(), req("alias"))
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Provider != "b" {
		t.Fatalf("err = %v, want last error from b", err)
	}
}

func TestNoFallbackAfterCancel(t *testing.T) {
	a := &fakeProvider{name: "a", err: &provider.Error{Provider: "a", Err: context.Canceled}}
	b := &fakeProvider{name: "b"}
	r := newRouter(t, a, b)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := r.Complete(ctx, req("alias")); err == nil {
		t.Fatal("expected error")
	}
	if len(b.calls) != 0 {
		t.Error("must not fall back once the client is gone")
	}
}

func TestResolve(t *testing.T) {
	r := newRouter(t, &fakeProvider{name: "a"})

	targets, err := r.Resolve("a/a-model")
	if err != nil || len(targets) != 1 || targets[0].Model != "a-model" {
		t.Errorf("direct addressing: %v %v", targets, err)
	}
	// Only configured models: any other name would escape pricing and pile up breakers.
	for _, m := range []string{"nope", "zzz/model", "a/", "a/made-up"} {
		if _, err := r.Resolve(m); !errors.Is(err, ErrUnknownModel) {
			t.Errorf("Resolve(%q) err = %v, want ErrUnknownModel", m, err)
		}
	}
	if got := r.Models(); len(got) != 1 || got[0] != "alias" {
		t.Errorf("Models() = %v", got)
	}
}

// recordingObserver captures routing events.
type recordingObserver struct {
	attempts  []string // provider:outcome
	fallbacks []string // model<-provider
	retries   []string // provider
	skips     []string // provider:reason
	breakers  []string // provider/model:state
	health    []string // provider:healthy
}

func (o *recordingObserver) ObserveAttempt(p string, _ time.Duration, err error) {
	outcome := "ok"
	if err != nil {
		outcome = "err"
	}
	o.attempts = append(o.attempts, p+":"+outcome)
}

func (o *recordingObserver) ObserveFallback(model, from string) {
	o.fallbacks = append(o.fallbacks, model+"<-"+from)
}

func (o *recordingObserver) ObserveRetry(p string) { o.retries = append(o.retries, p) }

func (o *recordingObserver) ObserveSkip(p, reason string) { o.skips = append(o.skips, p+":"+reason) }

func (o *recordingObserver) ObserveBreakerState(p, model, state string) {
	o.breakers = append(o.breakers, p+"/"+model+":"+state)
}

func (o *recordingObserver) ObserveHealth(p string, healthy bool) {
	o.health = append(o.health, fmt.Sprintf("%s:%v", p, healthy))
}

var (
	exporterOnce sync.Once
	exporter     *tracetest.InMemoryExporter
)

// spanExporter installs one in-memory tracer provider for the whole test
// binary and empties it. The global provider only delegates to the first one
// ever set, so swapping providers per test would lose spans under -count=N.
func spanExporter() *tracetest.InMemoryExporter {
	exporterOnce.Do(func() {
		exporter = tracetest.NewInMemoryExporter()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter)))
	})
	exporter.Reset()
	return exporter
}

func TestObserverAndSpans(t *testing.T) {
	exporter := spanExporter()

	a := &fakeProvider{name: "a", err: &provider.Error{Provider: "a", StatusCode: 503}}
	b := &fakeProvider{name: "b"}
	obs := &recordingObserver{}
	r := newRouter(t, a, b).WithObserver(obs)

	if _, _, err := r.Complete(context.Background(), req("alias")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(obs.attempts, ","); got != "a:err,b:ok" {
		t.Errorf("attempts = %s", got)
	}
	if got := strings.Join(obs.fallbacks, ","); got != "alias<-a" {
		t.Errorf("fallbacks = %s", got)
	}

	spans := exporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want one per attempt", len(spans))
	}
	if spans[0].Name != "chat a-model" || spans[0].Status.Code != codes.Error {
		t.Errorf("failed attempt span = %s %v", spans[0].Name, spans[0].Status)
	}
	if spans[1].Name != "chat b-model" || spans[1].Status.Code == codes.Error {
		t.Errorf("successful attempt span = %s %v", spans[1].Name, spans[1].Status)
	}
	attrs := map[string]string{}
	for _, kv := range spans[1].Attributes {
		attrs[string(kv.Key)] = kv.Value.String()
	}
	if attrs["gen_ai.provider.name"] != "b" || attrs["switchyard.model_alias"] != "alias" || attrs["switchyard.attempt"] != "2" {
		t.Errorf("span attributes = %v", attrs)
	}
}
