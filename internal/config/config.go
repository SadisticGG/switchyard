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
	Providers []Provider `yaml:"providers"`
	Models    []Model    `yaml:"models"`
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
	// Mock configures the mock provider.
	Mock MockOptions `yaml:"mock"`

	// APIKey is resolved from APIKeyEnv at load time.
	APIKey string `yaml:"-"`
}

// MockOptions configures the built-in mock provider.
type MockOptions struct {
	// Latency is applied before a response and between stream chunks.
	Latency time.Duration `yaml:"latency"`
	// FailStatus makes every request fail with this HTTP status (0 = never).
	FailStatus int `yaml:"fail_status"`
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
		if env := cfg.Providers[i].APIKeyEnv; env != "" {
			cfg.Providers[i].APIKey = os.Getenv(env)
		}
	}
	return &cfg, nil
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
	return errors.Join(errs...)
}
