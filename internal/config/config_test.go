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
