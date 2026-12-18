package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/telemetry"
)

// Clients learn that a provider failed, not where it lives or what key it got.
func TestUpstreamErrorsDoNotLeak(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		body   string
		reveal bool
	}{
		"credentials":  {status: 401, body: "Incorrect API key provided: sk-SECRET"},
		"server error": {status: 500, body: "db SECRET.internal:5432 refused"},
		"bad request":  {status: 400, body: "SECRET is not a valid parameter", reveal: true},
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := upstreamEnv(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprintf(w, `{"error":{"message":%q}}`, tt.body)
			})
			b, _ := io.ReadAll(post(t, url, `{"model":"m","messages":[{"role":"user","content":"x"}]}`).Body)
			if got := strings.Contains(string(b), "SECRET"); got != tt.reveal {
				t.Errorf("body = %s, upstream text visible: %v, want %v", b, got, tt.reveal)
			}
		})
	}

	up := httptest.NewServer(nil)
	addr := strings.TrimPrefix(up.URL, "http://")
	up.Close()
	err := clientMessage(fmt.Errorf("wrapped: %w", &provider.Error{Provider: "up", Err: fmt.Errorf("dial tcp %s", addr)}))
	if strings.Contains(err, addr) {
		t.Errorf("network error names the address: %s", err)
	}
}

// Metrics are only on the public listener when a path is set on purpose.
func TestMetricsAreNotPublicByDefault(t *testing.T) {
	env := newTestEnv(t, false, func(o *Options) { o.Metrics = telemetry.NewMetrics("test") })
	if resp := do(t, env.srv, http.MethodGet, "/metrics", "", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /metrics = %d, want 404", resp.StatusCode)
	}
}
