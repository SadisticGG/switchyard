// Package telemetry holds the gateway's Prometheus metrics and OpenTelemetry setup.
package telemetry

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/SadisticGG/switchyard/internal/provider"
)

const namespace = "switchyard"

// LLM calls take seconds, not milliseconds: default Prometheus buckets stop too early.
var (
	durationBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 15, 30, 60, 120}
	ttftBuckets     = []float64{0.025, 0.05, 0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 5, 10}
)

// Metrics records gateway metrics. A nil *Metrics is valid and records nothing,
// so instrumented code never has to check whether metrics are enabled.
//
// Labels are deliberately low-cardinality: no key IDs or request IDs, only
// values bounded by configuration (routes, providers, model aliases).
type Metrics struct {
	registry *prometheus.Registry

	httpRequests     *prometheus.CounterVec
	httpDuration     *prometheus.HistogramVec
	httpInFlight     prometheus.Gauge
	upstreamAttempts *prometheus.CounterVec
	upstreamDuration *prometheus.HistogramVec
	fallbacks        *prometheus.CounterVec
	ttft             *prometheus.HistogramVec
	tokens           *prometheus.CounterVec
	cost             *prometheus.CounterVec
	rejections       *prometheus.CounterVec
	cacheLookups     *prometheus.CounterVec
	cacheWrites      *prometheus.CounterVec
	cacheSaved       *prometheus.CounterVec
	cacheSimilarity  prometheus.Histogram
	embedDuration    *prometheus.HistogramVec
	retries          *prometheus.CounterVec
	skips            *prometheus.CounterVec
	breakerState     *prometheus.GaugeVec
	breakerChanges   *prometheus.CounterVec
	providerHealthy  *prometheus.GaugeVec
}

// NewMetrics creates the metrics on their own registry, plus Go runtime,
// process and build-info collectors.
func NewMetrics(version string) *Metrics {
	reg := prometheus.NewRegistry()
	f := func(c prometheus.Collector) { reg.MustRegister(c) }
	m := &Metrics{registry: reg}

	m.httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "http_requests_total",
		Help: "HTTP requests by route pattern and status code.",
	}, []string{"route", "status"})
	m.httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: "http_request_duration_seconds",
		Help:    "Time to serve a request, until the last byte for streams.",
		Buckets: durationBuckets,
	}, []string{"route"})
	m.httpInFlight = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: "http_requests_in_flight",
		Help: "Requests currently being served.",
	})
	m.upstreamAttempts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "upstream_attempts_total",
		Help: "Calls to providers by outcome: success, retryable_error, error, canceled.",
	}, []string{"provider", "outcome"})
	m.upstreamDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: "upstream_attempt_duration_seconds",
		Help:    "Time until a provider answered: full response, or response headers for streams.",
		Buckets: durationBuckets,
	}, []string{"provider"})
	m.fallbacks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "fallbacks_total",
		Help: "Times a model alias moved on to its next target, by the provider that failed.",
	}, []string{"model", "from_provider"})
	m.ttft = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: "time_to_first_token_seconds",
		Help:    "Streaming: time from request start to the first chunk sent to the client.",
		Buckets: ttftBuckets,
	}, []string{"provider"})
	m.tokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "tokens_total",
		Help: "Tokens reported by providers, by type: prompt or completion.",
	}, []string{"provider", "model", "type"})
	m.cost = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "cost_usd_total",
		Help: "Spend in USD computed from the price table.",
	}, []string{"provider", "model"})
	m.rejections = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "rejections_total",
		Help: "Requests refused before routing: unauthorized, model_not_allowed, rate_limited, budget_exceeded.",
	}, []string{"reason"})
	m.cacheLookups = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "cache_lookups_total",
		Help: "Cache lookups by kind (exact, semantic) and result (hit, miss, error).",
	}, []string{"kind", "result"})
	m.cacheWrites = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "cache_writes_total",
		Help: "Cache writes by kind and result (ok, error, dropped).",
	}, []string{"kind", "result"})
	m.cacheSaved = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "cache_saved_usd_total",
		Help: "What requests served from the cache would have cost upstream.",
	}, []string{"kind"})
	m.cacheSimilarity = prometheus.NewHistogram(prometheus.HistogramOpts{
		Namespace: namespace, Name: "cache_semantic_similarity",
		Help:    "Cosine similarity of the nearest cached prompt, hit or not: use it to tune the threshold.",
		Buckets: []float64{0.5, 0.6, 0.7, 0.8, 0.85, 0.9, 0.92, 0.94, 0.96, 0.98, 0.99, 1},
	})
	m.embedDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: "embedding_duration_seconds",
		Help:    "Time to embed a prompt for the semantic cache, by outcome.",
		Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5},
	}, []string{"outcome"})
	m.retries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "upstream_retries_total",
		Help: "Repeated attempts on the same target after a transient failure.",
	}, []string{"provider"})
	m.skips = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "upstream_skips_total",
		Help: "Targets passed over without a call, by reason: circuit_open, unhealthy.",
	}, []string{"provider", "reason"})
	m.breakerState = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: "circuit_breaker_state",
		Help: "1 for the current state (closed, half_open, open) of each provider model's breaker.",
	}, []string{"provider", "model", "state"})
	m.breakerChanges = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "circuit_breaker_transitions_total",
		Help: "Breaker state changes, by the state entered.",
	}, []string{"provider", "model", "state"})
	m.providerHealthy = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: "provider_healthy",
		Help: "1 while a provider passes its health checks, 0 while it is out of rotation.",
	}, []string{"provider"})
	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: "build_info",
		Help:        "Always 1; labels carry the build version.",
		ConstLabels: prometheus.Labels{"version": version, "go_version": runtime.Version()},
	})
	buildInfo.Set(1)

	for _, c := range []prometheus.Collector{
		m.httpRequests, m.httpDuration, m.httpInFlight, m.upstreamAttempts, m.upstreamDuration,
		m.fallbacks, m.ttft, m.tokens, m.cost, m.rejections, buildInfo,
		m.cacheLookups, m.cacheWrites, m.cacheSaved, m.cacheSimilarity, m.embedDuration,
		m.retries, m.skips, m.breakerState, m.breakerChanges, m.providerHealthy,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	} {
		f(c)
	}
	return m
}

// Handler serves the metrics in the Prometheus exposition format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{Registry: m.registry})
}

// RegisterCounterFunc exposes a counter whose value is read on each scrape.
func (m *Metrics) RegisterCounterFunc(name, help string, fn func() float64) {
	if m == nil {
		return
	}
	m.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
		Namespace: namespace, Name: name, Help: help,
	}, fn))
}

// TrackInFlight increments the in-flight gauge and returns a func that decrements it.
func (m *Metrics) TrackInFlight() func() {
	if m == nil {
		return func() {}
	}
	m.httpInFlight.Inc()
	return m.httpInFlight.Dec
}

// ObserveHTTP records a finished HTTP request.
func (m *Metrics) ObserveHTTP(route string, status int, d time.Duration) {
	if m == nil {
		return
	}
	m.httpRequests.WithLabelValues(route, strconv.Itoa(status)).Inc()
	m.httpDuration.WithLabelValues(route).Observe(d.Seconds())
}

// ObserveAttempt records one call to a provider.
func (m *Metrics) ObserveAttempt(providerName string, d time.Duration, err error) {
	if m == nil {
		return
	}
	m.upstreamAttempts.WithLabelValues(providerName, Outcome(err)).Inc()
	m.upstreamDuration.WithLabelValues(providerName).Observe(d.Seconds())
}

// ObserveFallback records a model alias moving past a failed provider.
func (m *Metrics) ObserveFallback(model, fromProvider string) {
	if m == nil {
		return
	}
	m.fallbacks.WithLabelValues(model, fromProvider).Inc()
}

// ObserveRetry implements router.Observer.
func (m *Metrics) ObserveRetry(providerName string) {
	if m == nil {
		return
	}
	m.retries.WithLabelValues(providerName).Inc()
}

// ObserveSkip implements router.Observer.
func (m *Metrics) ObserveSkip(providerName, reason string) {
	if m == nil {
		return
	}
	m.skips.WithLabelValues(providerName, reason).Inc()
}

// breakerStates are the values of the state label, one-hot per breaker.
var breakerStates = []string{"closed", "half_open", "open"}

// ObserveBreakerState implements router.Observer.
func (m *Metrics) ObserveBreakerState(providerName, model, state string) {
	if m == nil {
		return
	}
	for _, s := range breakerStates {
		v := 0.0
		if s == state {
			v = 1
		}
		m.breakerState.WithLabelValues(providerName, model, s).Set(v)
	}
	m.breakerChanges.WithLabelValues(providerName, model, state).Inc()
}

// InitBreaker exports a breaker as closed before its first transition.
func (m *Metrics) InitBreaker(providerName, model string) {
	if m == nil {
		return
	}
	for _, s := range breakerStates {
		v := 0.0
		if s == "closed" {
			v = 1
		}
		m.breakerState.WithLabelValues(providerName, model, s).Set(v)
	}
}

// InitProvider exports a provider as healthy before its first health check,
// so dashboards show it from the start.
func (m *Metrics) InitProvider(providerName string) {
	if m == nil {
		return
	}
	m.providerHealthy.WithLabelValues(providerName).Set(1)
}

// ObserveHealth implements router.Observer.
func (m *Metrics) ObserveHealth(providerName string, healthy bool) {
	if m == nil {
		return
	}
	v := 0.0
	if healthy {
		v = 1
	}
	m.providerHealthy.WithLabelValues(providerName).Set(v)
}

// ObserveTimeToFirstToken records streaming latency to the first chunk.
func (m *Metrics) ObserveTimeToFirstToken(providerName string, d time.Duration) {
	if m == nil {
		return
	}
	m.ttft.WithLabelValues(providerName).Observe(d.Seconds())
}

// ObserveUsage records tokens and cost of a completed request.
func (m *Metrics) ObserveUsage(providerName, model string, prompt, completion int, costMicros int64) {
	if m == nil {
		return
	}
	m.tokens.WithLabelValues(providerName, model, "prompt").Add(float64(prompt))
	m.tokens.WithLabelValues(providerName, model, "completion").Add(float64(completion))
	if costMicros > 0 {
		m.cost.WithLabelValues(providerName, model).Add(float64(costMicros) / 1e6)
	}
}

// ObserveCacheLookup implements cache.Observer.
func (m *Metrics) ObserveCacheLookup(kind, result string) {
	if m == nil {
		return
	}
	m.cacheLookups.WithLabelValues(kind, result).Inc()
}

// ObserveCacheWrite implements cache.Observer.
func (m *Metrics) ObserveCacheWrite(kind, result string) {
	if m == nil {
		return
	}
	m.cacheWrites.WithLabelValues(kind, result).Inc()
}

// ObserveSemanticSimilarity implements cache.Observer.
func (m *Metrics) ObserveSemanticSimilarity(similarity float64) {
	if m == nil {
		return
	}
	m.cacheSimilarity.Observe(similarity)
}

// ObserveEmbedding implements cache.Observer.
func (m *Metrics) ObserveEmbedding(d time.Duration, err error) {
	if m == nil {
		return
	}
	outcome := "success"
	if err != nil {
		outcome = "error"
	}
	m.embedDuration.WithLabelValues(outcome).Observe(d.Seconds())
}

// ObserveCacheSaving records the upstream cost avoided by a cache hit.
func (m *Metrics) ObserveCacheSaving(kind string, savedMicros int64) {
	if m == nil || savedMicros <= 0 {
		return
	}
	m.cacheSaved.WithLabelValues(kind).Add(float64(savedMicros) / 1e6)
}

// Rejection reasons.
const (
	RejectUnauthorized    = "unauthorized"
	RejectModelNotAllowed = "model_not_allowed"
	RejectRateLimited     = "rate_limited"
	RejectBudgetExceeded  = "budget_exceeded"
)

// ObserveRejection records a request refused before routing.
func (m *Metrics) ObserveRejection(reason string) {
	if m == nil {
		return
	}
	m.rejections.WithLabelValues(reason).Inc()
}

// Outcome classifies a provider call result for metrics and traces.
func Outcome(err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case provider.IsRetryable(err):
		return "retryable_error"
	default:
		return "error"
	}
}
