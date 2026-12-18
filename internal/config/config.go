// Package config loads and validates the gateway configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Provider types supported by the gateway.
const (
	TypeOpenAI    = "openai"
	TypeAnthropic = "anthropic"
	TypeMock      = "mock"
)

// Config is the root of the YAML configuration file.
type Config struct {
	Server    Server     `yaml:"server"`
	Auth      Auth       `yaml:"auth"`
	Storage   Storage    `yaml:"storage"`
	Telemetry Telemetry  `yaml:"telemetry"`
	Cache     Cache      `yaml:"cache"`
	Providers []Provider `yaml:"providers"`
	Models    []Model    `yaml:"models"`
	Pricing   []Price    `yaml:"pricing"`
}

// Auth configures virtual API keys.
type Auth struct {
	// Enabled requires a gateway key on every /v1 request.
	Enabled bool `yaml:"enabled"`
	// AdminTokenEnv names the env var holding the admin API token.
	// The admin API is disabled when the token is empty.
	AdminTokenEnv string `yaml:"admin_token_env"`
	// KeyCacheTTL is how long validated keys are cached in memory.
	KeyCacheTTL time.Duration `yaml:"key_cache_ttl"`

	AdminToken string `yaml:"-"`
}

// Storage selects backends. Empty values fall back to in-memory implementations.
type Storage struct {
	// PostgresDSNEnv names the env var holding the PostgreSQL connection string.
	PostgresDSNEnv string `yaml:"postgres_dsn_env"`
	// RedisAddr is host:port of Redis, used for rate limits and spend counters.
	RedisAddr string `yaml:"redis_addr"`
	// RedisPasswordEnv names the env var holding the Redis password, if any.
	RedisPasswordEnv string `yaml:"redis_password_env"`

	PostgresDSN   string `yaml:"-"`
	RedisPassword string `yaml:"-"`
}

// Telemetry configures metrics and tracing.
type Telemetry struct {
	// MetricsPath serves Prometheus metrics on the main listener. Default /metrics.
	MetricsPath string  `yaml:"metrics_path"`
	Tracing     Tracing `yaml:"tracing"`
}

// Tracing configures OpenTelemetry trace export over OTLP/HTTP.
type Tracing struct {
	Enabled bool `yaml:"enabled"`
	// Endpoint is the OTLP/HTTP base URL, e.g. http://jaeger:4318.
	// Empty means the standard OTEL_EXPORTER_OTLP_* environment variables.
	Endpoint string `yaml:"endpoint"`
	// SampleRatio is the share of new traces to keep, 0..1. Default 1.
	SampleRatio *float64 `yaml:"sample_ratio"`
}

// Cache configures response caching.
type Cache struct {
	// Shared lets API keys reuse each other's cached answers. Off by default:
	// a semantic hit returns an answer to someone else's (similar) question,
	// which may contain that tenant's data.
	Shared   bool          `yaml:"shared"`
	Exact    ExactCache    `yaml:"exact"`
	Semantic SemanticCache `yaml:"semantic"`
}

// ExactCache serves byte-identical requests from Redis (or memory).
type ExactCache struct {
	Enabled bool          `yaml:"enabled"`
	TTL     time.Duration `yaml:"ttl"` // default 1h
	// MaxEntries bounds the in-memory backend. Redis relies on its own eviction policy.
	MaxEntries int `yaml:"max_entries"` // default 10000
}

// SemanticCache serves requests whose last user message is close in meaning
// to a cached one and whose everything else (model, system prompt, history,
// parameters) is identical.
type SemanticCache struct {
	Enabled bool          `yaml:"enabled"`
	TTL     time.Duration `yaml:"ttl"` // default 24h
	// Threshold is the minimum cosine similarity for a hit, (0, 1]. Default 0.95.
	Threshold float64   `yaml:"threshold"`
	Embedding Embedding `yaml:"embedding"`
}

// Embedding selects the embedding model used by the semantic cache.
type Embedding struct {
	// Provider names an openai (any OpenAI-compatible /embeddings API) or mock provider.
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	// Dimensions of the model's vectors, e.g. 1536 for text-embedding-3-small.
	// Defaults to 256 for the mock provider.
	Dimensions int `yaml:"dimensions"`
}

// Price is a model's price in USD per million tokens.
type Price struct {
	Provider string  `yaml:"provider"`
	Model    string  `yaml:"model"`
	Input    float64 `yaml:"input"`
	Output   float64 `yaml:"output"`
}

// Server holds HTTP server settings.
type Server struct {
	Addr            string        `yaml:"addr"`
	LogLevel        string        `yaml:"log_level"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
}

// Provider describes one upstream LLM provider.
type Provider struct {
	Name    string `yaml:"name"`
	Type    string `yaml:"type"`
	BaseURL string `yaml:"base_url"`
	// APIKeyEnv names the environment variable holding the API key.
	// Keys are never stored in the config file itself.
	APIKeyEnv string `yaml:"api_key_env"`
	// Timeout is how long to wait for the provider to start responding.
	Timeout time.Duration `yaml:"timeout"`
	// DefaultMaxTokens is used when the provider requires max_tokens
	// (Anthropic) and the client did not send it.
	DefaultMaxTokens int `yaml:"default_max_tokens"`
	// DisableStreamUsage stops the gateway from asking OpenAI-compatible
	// providers for usage in streams (for upstreams that reject stream_options).
	// Streamed requests to such providers are then not billed.
	DisableStreamUsage bool `yaml:"disable_stream_usage"`
	// Mock configures the mock provider.
	Mock MockOptions `yaml:"mock"`

	// APIKey is resolved from APIKeyEnv at load time.
	APIKey string `yaml:"-"`
}

// MockOptions configures the built-in mock provider.
type MockOptions struct {
	// Latency is applied before a response and between stream chunks.
	Latency time.Duration `yaml:"latency"`
	// Jitter adds a random extra delay in [0, Jitter) to Latency.
	Jitter time.Duration `yaml:"jitter"`
	// FailStatus makes every request fail with this HTTP status (0 = never).
	FailStatus int `yaml:"fail_status"`
	// FailRate makes a random share of requests (0..1) fail with 503.
	FailRate float64 `yaml:"fail_rate"`
}

// Model is a public model alias that clients use in the "model" field.
type Model struct {
	Name string `yaml:"name"`
	// Targets are tried in order until one succeeds.
	Targets []Target `yaml:"targets"`
}

// Target points an alias at a concrete model of a provider.
type Target struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

// Load reads, parses and validates the config file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(data)
}

// Parse parses and validates YAML config data.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	for i := range cfg.Providers {
		cfg.Providers[i].APIKey = getenv(cfg.Providers[i].APIKeyEnv)
	}
	cfg.Auth.AdminToken = getenv(cfg.Auth.AdminTokenEnv)
	cfg.Storage.PostgresDSN = getenv(cfg.Storage.PostgresDSNEnv)
	cfg.Storage.RedisPassword = getenv(cfg.Storage.RedisPasswordEnv)
	return &cfg, nil
}

func getenv(name string) string {
	if name == "" {
		return ""
	}
	return os.Getenv(name)
}

func (c *Config) applyDefaults() {
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.Server.LogLevel == "" {
		c.Server.LogLevel = "info"
	}
	if c.Server.ShutdownTimeout == 0 {
		c.Server.ShutdownTimeout = 15 * time.Second
	}
	if c.Auth.KeyCacheTTL == 0 {
		c.Auth.KeyCacheTTL = 30 * time.Second
	}
	if c.Telemetry.MetricsPath == "" {
		c.Telemetry.MetricsPath = "/metrics"
	}
	if c.Telemetry.Tracing.SampleRatio == nil {
		one := 1.0
		c.Telemetry.Tracing.SampleRatio = &one
	}
	if c.Cache.Exact.TTL == 0 {
		c.Cache.Exact.TTL = time.Hour
	}
	if c.Cache.Exact.MaxEntries == 0 {
		c.Cache.Exact.MaxEntries = 10_000
	}
	if c.Cache.Semantic.TTL == 0 {
		c.Cache.Semantic.TTL = 24 * time.Hour
	}
	if c.Cache.Semantic.Threshold == 0 {
		c.Cache.Semantic.Threshold = 0.95
	}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Timeout == 0 {
			p.Timeout = 60 * time.Second
		}
		if p.DefaultMaxTokens == 0 {
			p.DefaultMaxTokens = 4096
		}
		if p.BaseURL == "" {
			switch p.Type {
			case TypeOpenAI:
				p.BaseURL = "https://api.openai.com/v1"
			case TypeAnthropic:
				p.BaseURL = "https://api.anthropic.com"
			}
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
	}
}

func (c *Config) validate() error {
	var errs []error
	providers := make(map[string]bool, len(c.Providers))

	if len(c.Providers) == 0 {
		errs = append(errs, errors.New("at least one provider is required"))
	}
	for i, p := range c.Providers {
		switch {
		case p.Name == "":
			errs = append(errs, fmt.Errorf("providers[%d]: name is required", i))
		case strings.Contains(p.Name, "/"):
			errs = append(errs, fmt.Errorf("providers[%d]: name %q must not contain '/'", i, p.Name))
		case providers[p.Name]:
			errs = append(errs, fmt.Errorf("providers[%d]: duplicate name %q", i, p.Name))
		}
		providers[p.Name] = true

		switch p.Type {
		case TypeOpenAI, TypeAnthropic, TypeMock:
		default:
			errs = append(errs, fmt.Errorf("providers[%d] %q: unknown type %q (want openai, anthropic or mock)", i, p.Name, p.Type))
		}
		if p.Mock.FailRate < 0 || p.Mock.FailRate > 1 {
			errs = append(errs, fmt.Errorf("providers[%d] %q: mock.fail_rate must be between 0 and 1", i, p.Name))
		}
	}

	models := make(map[string]bool, len(c.Models))
	for i, m := range c.Models {
		if m.Name == "" {
			errs = append(errs, fmt.Errorf("models[%d]: name is required", i))
		}
		if models[m.Name] {
			errs = append(errs, fmt.Errorf("models[%d]: duplicate name %q", i, m.Name))
		}
		models[m.Name] = true

		if len(m.Targets) == 0 {
			errs = append(errs, fmt.Errorf("models[%d] %q: at least one target is required", i, m.Name))
		}
		for j, t := range m.Targets {
			if !providers[t.Provider] {
				errs = append(errs, fmt.Errorf("models[%d] %q targets[%d]: unknown provider %q", i, m.Name, j, t.Provider))
			}
			if t.Model == "" {
				errs = append(errs, fmt.Errorf("models[%d] %q targets[%d]: model is required", i, m.Name, j))
			}
		}
	}

	if !strings.HasPrefix(c.Telemetry.MetricsPath, "/") {
		errs = append(errs, fmt.Errorf("telemetry.metrics_path %q must start with '/'", c.Telemetry.MetricsPath))
	}
	if r := *c.Telemetry.Tracing.SampleRatio; r < 0 || r > 1 {
		errs = append(errs, fmt.Errorf("telemetry.tracing.sample_ratio must be between 0 and 1, got %v", r))
	}

	errs = append(errs, c.validateCache()...)

	prices := make(map[string]bool, len(c.Pricing))
	for i, p := range c.Pricing {
		id := p.Provider + "/" + p.Model
		switch {
		case !providers[p.Provider]:
			errs = append(errs, fmt.Errorf("pricing[%d]: unknown provider %q", i, p.Provider))
		case p.Model == "":
			errs = append(errs, fmt.Errorf("pricing[%d]: model is required", i))
		case p.Input < 0 || p.Output < 0:
			errs = append(errs, fmt.Errorf("pricing[%d] %s: prices must not be negative", i, id))
		case prices[id]:
			errs = append(errs, fmt.Errorf("pricing[%d]: duplicate price for %s", i, id))
		}
		prices[id] = true
	}
	return errors.Join(errs...)
}

func (c *Config) validateCache() []error {
	var errs []error
	if c.Cache.Exact.TTL < 0 || c.Cache.Semantic.TTL < 0 {
		errs = append(errs, errors.New("cache: ttl must not be negative"))
	}
	if c.Cache.Exact.MaxEntries < 0 {
		errs = append(errs, errors.New("cache.exact.max_entries must not be negative"))
	}
	sc := &c.Cache.Semantic
	if !sc.Enabled {
		return errs
	}
	if sc.Threshold <= 0 || sc.Threshold > 1 {
		errs = append(errs, fmt.Errorf("cache.semantic.threshold must be in (0, 1], got %v", sc.Threshold))
	}
	var p *Provider
	for i := range c.Providers {
		if c.Providers[i].Name == sc.Embedding.Provider {
			p = &c.Providers[i]
		}
	}
	switch {
	case p == nil:
		errs = append(errs, fmt.Errorf("cache.semantic.embedding.provider: unknown provider %q", sc.Embedding.Provider))
	case p.Type == TypeAnthropic:
		errs = append(errs, fmt.Errorf("cache.semantic.embedding.provider %q: anthropic has no embeddings API, use an openai or mock provider", p.Name))
	case p.Type == TypeMock && sc.Embedding.Dimensions == 0:
		sc.Embedding.Dimensions = 256
	case p.Type == TypeOpenAI && sc.Embedding.Model == "":
		errs = append(errs, errors.New("cache.semantic.embedding.model is required"))
	}
	if sc.Embedding.Dimensions <= 0 || sc.Embedding.Dimensions > 16000 {
		errs = append(errs, fmt.Errorf("cache.semantic.embedding.dimensions must be in 1..16000, got %d", sc.Embedding.Dimensions))
	}
	return errs
}
