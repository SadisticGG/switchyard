package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/SadisticGG/switchyard/internal/provider"
)

func TestNilMetricsIsSafe(t *testing.T) {
	var m *Metrics
	m.ObserveHTTP("x", 200, time.Second)
	m.ObserveAttempt("p", time.Second, nil)
	m.ObserveFallback("m", "p")
	m.ObserveTimeToFirstToken("p", time.Second)
	m.ObserveUsage("p", "m", 1, 2, 3)
	m.ObserveRejection(RejectUnauthorized)
	m.RegisterCounterFunc("x", "x", func() float64 { return 0 })
	m.TrackInFlight()()
}

func TestOutcome(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{nil, "success"},
		{&provider.Error{StatusCode: 503}, "retryable_error"},
		{&provider.Error{StatusCode: 400}, "error"},
		{fmt.Errorf("wrapped: %w", context.Canceled), "canceled"},
		{errors.New("other"), "error"},
	}
	for _, tt := range tests {
		if got := Outcome(tt.err); got != tt.want {
			t.Errorf("Outcome(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func TestMetricsValues(t *testing.T) {
	m := NewMetrics("v-test")

	m.ObserveHTTP("POST /v1/chat/completions", 200, 300*time.Millisecond)
	m.ObserveHTTP("POST /v1/chat/completions", 200, 2*time.Second)
	m.ObserveHTTP("POST /v1/chat/completions", 502, time.Second)
	m.ObserveAttempt("openai", time.Second, &provider.Error{StatusCode: 429})
	m.ObserveAttempt("openai", time.Second, nil)
	m.ObserveFallback("smart", "openai")
	m.ObserveUsage("openai", "gpt", 10, 20, 1_500_000)
	m.ObserveUsage("openai", "gpt", 5, 5, 0) // unpriced: tokens count, cost does not
	m.ObserveRejection(RejectBudgetExceeded)
	done := m.TrackInFlight()

	check := func(name string, got, want float64) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	check("http 200", testutil.ToFloat64(m.httpRequests.WithLabelValues("POST /v1/chat/completions", "200")), 2)
	check("http 502", testutil.ToFloat64(m.httpRequests.WithLabelValues("POST /v1/chat/completions", "502")), 1)
	check("retryable attempts", testutil.ToFloat64(m.upstreamAttempts.WithLabelValues("openai", "retryable_error")), 1)
	check("successful attempts", testutil.ToFloat64(m.upstreamAttempts.WithLabelValues("openai", "success")), 1)
	check("fallbacks", testutil.ToFloat64(m.fallbacks.WithLabelValues("smart", "openai")), 1)
	check("prompt tokens", testutil.ToFloat64(m.tokens.WithLabelValues("openai", "gpt", "prompt")), 15)
	check("completion tokens", testutil.ToFloat64(m.tokens.WithLabelValues("openai", "gpt", "completion")), 25)
	check("cost", testutil.ToFloat64(m.cost.WithLabelValues("openai", "gpt")), 1.5)
	check("rejections", testutil.ToFloat64(m.rejections.WithLabelValues(RejectBudgetExceeded)), 1)
	check("in flight", testutil.ToFloat64(m.httpInFlight), 1)
	done()
	check("in flight after done", testutil.ToFloat64(m.httpInFlight), 0)
}

func TestMetricsHandler(t *testing.T) {
	m := NewMetrics("v-test")
	m.ObserveHTTP("GET /healthz", 200, time.Millisecond)
	m.RegisterCounterFunc("usage_events_dropped_total", "help", func() float64 { return 7 })

	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)

	for _, want := range []string{
		`switchyard_http_requests_total{route="GET /healthz",status="200"} 1`,
		`switchyard_build_info{go_version=`,
		`version="v-test"`,
		`switchyard_usage_events_dropped_total 7`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output is missing %q", want)
		}
	}
}
