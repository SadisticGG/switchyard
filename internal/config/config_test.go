package config

import (
	"strings"
	"testing"
	"time"
)

func TestParseValidAppliesDefaults(t *testing.T) {
	t.Setenv("TEST_OPENAI_KEY", "sk-test")
	cfg, err := Parse([]byte(`
providers:
  - name: openai
    type: openai
    api_key_env: TEST_OPENAI_KEY
  - name: claude
    type: anthropic
    base_url: https://example.com/
models:
  - name: smart
    targets:
      - { provider: claude, model: c1 }
      - { provider: openai, model: o1 }
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.Addr != ":8080" || cfg.Server.ShutdownTimeout != 15*time.Second {
		t.Errorf("server defaults not applied: %+v", cfg.Server)
	}
	if got := cfg.Providers[0]; got.BaseURL != "https://api.openai.com/v1" || got.APIKey != "sk-test" || got.Timeout != 60*time.Second {
		t.Errorf("openai provider = %+v", got)
	}
	if got := cfg.Providers[1]; got.BaseURL != "https://example.com" || got.DefaultMaxTokens != 4096 {
		t.Errorf("anthropic provider = %+v", got)
	}
	if len(cfg.Models[0].Targets) != 2 {
		t.Errorf("targets = %+v", cfg.Models[0].Targets)
	}
}

func TestParseRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name, yaml, wantErr string
	}{
		{"no providers", `models: []`, "at least one provider"},
		{"unknown type", `providers: [{name: a, type: magic}]`, `unknown type "magic"`},
		{"duplicate provider", `providers: [{name: a, type: mock}, {name: a, type: mock}]`, `duplicate name "a"`},
		{"slash in name", `providers: [{name: a/b, type: mock}]`, "must not contain '/'"},
		{"unknown target provider", `
providers: [{name: a, type: mock}]
models: [{name: m, targets: [{provider: b, model: x}]}]`, `unknown provider "b"`},
		{"no targets", `
providers: [{name: a, type: mock}]
models: [{name: m}]`, "at least one target"},
		{"pricing unknown provider", `
providers: [{name: a, type: mock}]
pricing: [{provider: b, model: x, input: 1, output: 1}]`, `pricing[0]: unknown provider "b"`},
		{"negative price", `
providers: [{name: a, type: mock}]
pricing: [{provider: a, model: x, input: -1, output: 1}]`, "must not be negative"},
		{"bad fail rate", `providers: [{name: a, type: mock, mock: {fail_rate: 1.5}}]`, "fail_rate must be between 0 and 1"},
		{"bad sample ratio", `
providers: [{name: a, type: mock}]
telemetry: {tracing: {sample_ratio: 2}}`, "sample_ratio must be between 0 and 1"},
		{"bad metrics path", `
providers: [{name: a, type: mock}]
telemetry: {metrics_path: metrics}`, "must start with"},
		{"semantic cache without provider", `
providers: [{name: a, type: mock}]
cache: {semantic: {enabled: true}}`, `unknown provider ""`},
		{"semantic cache on anthropic", `
providers: [{name: a, type: anthropic}]
cache: {semantic: {enabled: true, embedding: {provider: a, model: x, dimensions: 8}}}`, "no embeddings API"},
		{"semantic cache without dimensions", `
providers: [{name: a, type: openai}]
cache: {semantic: {enabled: true, embedding: {provider: a, model: text-embedding-3-small}}}`, "dimensions must be in 1..16000"},
		{"bad threshold", `
providers: [{name: a, type: mock}]
cache: {semantic: {enabled: true, threshold: 1.5, embedding: {provider: a}}}`, "threshold must be in (0, 1]"},
		{"unknown strategy", `
providers: [{name: a, type: mock}]
models: [{name: m, strategy: fastest, targets: [{provider: a, model: x}]}]`, `unknown strategy "fastest"`},
		{"too many retries", `
providers: [{name: a, type: mock}]
models: [{name: m, retry: {max_attempts: 11}, targets: [{provider: a, model: x}]}]`, "retry needs max_attempts in 1..10"},
		{"backoff cap below start", `
providers: [{name: a, type: mock}]
models: [{name: m, retry: {initial_backoff: 1s, max_backoff: 100ms}, targets: [{provider: a, model: x}]}]`, "max_backoff >= initial_backoff"},
		{"negative weight", `
providers: [{name: a, type: mock}]
models: [{name: m, targets: [{provider: a, model: x, weight: -1}]}]`, "weight and timeout must not be negative"},
		{"breaker cap below start", `
providers: [{name: a, type: mock, circuit_breaker: {open_timeout: 1m, max_open_timeout: 10s}}]`, "max_open_timeout >= open_timeout"},
		{"outage longer than period", `
providers: [{name: a, type: mock, mock: {outage: {every: 10s, duration: 20s}}}]`, "mock.outage needs every > duration"},
		{"unknown field", `
providers: [{name: a, type: mock, api_key: oops}]`, "field api_key not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestCacheDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`
providers: [{name: m, type: mock}]
cache:
  exact: {enabled: true}
  semantic: {enabled: true, embedding: {provider: m}}
`))
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Cache
	if c.Shared || c.Exact.TTL != time.Hour || c.Exact.MaxEntries != 10_000 ||
		c.Semantic.TTL != 24*time.Hour || c.Semantic.Threshold != 0.95 || c.Semantic.Embedding.Dimensions != 256 {
		t.Errorf("cache defaults = %+v", c)
	}
}

func TestRoutingDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`
providers: [{name: a, type: mock}]
models: [{name: m, targets: [{provider: a, model: x}]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	m, p := cfg.Models[0], cfg.Providers[0]
	if m.Strategy != StrategyFallback || m.Retry.MaxAttempts != 1 || m.Retry.InitialBackoff != 100*time.Millisecond ||
		m.Retry.MaxBackoff != 2*time.Second || m.Targets[0].Weight != 1 || m.Targets[0].Timeout != 0 {
		t.Errorf("model defaults = %+v", m)
	}
	cb, hc := p.CircuitBreaker, p.HealthCheck
	if cb.Disabled || cb.FailureThreshold != 5 || cb.OpenTimeout != 30*time.Second || cb.MaxOpenTimeout != 5*time.Minute {
		t.Errorf("breaker defaults = %+v", cb)
	}
	if hc.Interval != 0 || hc.Timeout != 5*time.Second || hc.UnhealthyThreshold != 2 || hc.HealthyThreshold != 1 {
		t.Errorf("health check defaults = %+v", hc)
	}
}

func TestShortAdminToken(t *testing.T) {
	const cfg = `
providers: [{name: a, type: mock}]
auth: {enabled: true, admin_token_env: TEST_ADMIN_TOKEN}`
	for token, ok := range map[string]bool{"": true, "short": false, "0123456789abcdef": true} {
		t.Setenv("TEST_ADMIN_TOKEN", token)
		if _, err := Parse([]byte(cfg)); (err == nil) != ok {
			t.Errorf("token %q: err = %v", token, err)
		}
	}
}
