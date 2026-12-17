package router

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/provider"
)

// health is the result of a provider's background probes. Without probes a
// provider is always healthy and only its breakers decide.
type health struct {
	mu      sync.Mutex
	healthy bool
	fails   int // consecutive failed probes
	passes  int // consecutive passed probes
	lastErr string
	checked time.Time
}

func newHealth() *health { return &health{healthy: true} }

func (h *health) ok() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.healthy
}

// report records a probe and returns whether the healthy flag flipped.
func (h *health) report(err error, cfg config.HealthCheck, now time.Time) (changed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checked = now
	if err != nil {
		h.fails, h.passes, h.lastErr = h.fails+1, 0, err.Error()
		if h.healthy && h.fails >= max(cfg.UnhealthyThreshold, 1) {
			h.healthy = false
			return true
		}
		return false
	}
	h.fails, h.passes, h.lastErr = 0, h.passes+1, ""
	if !h.healthy && h.passes >= max(cfg.HealthyThreshold, 1) {
		h.healthy = true
		return true
	}
	return false
}

// StartHealthChecks probes, until ctx is done, every provider that has a
// health_check interval and supports probing. It returns a function that
// waits for the probe loops to exit.
func (r *Router) StartHealthChecks(ctx context.Context, providers []config.Provider) (wait func()) {
	var wg sync.WaitGroup
	for _, pc := range providers {
		up, ok := r.upstreams[pc.Name]
		pinger, canPing := up.p.(provider.Pinger)
		if !ok || !canPing || pc.HealthCheck.Interval <= 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.probeLoop(ctx, pc.Name, pinger, up.health, pc.HealthCheck)
		}()
	}
	return wg.Wait
}

func (r *Router) probeLoop(ctx context.Context, name string, p provider.Pinger, h *health, cfg config.HealthCheck) {
	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		r.probe(ctx, name, p, h, cfg)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// probe runs one health check.
func (r *Router) probe(ctx context.Context, name string, p provider.Pinger, h *health, cfg config.HealthCheck) {
	pctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	err := p.Ping(pctx)
	cancel()
	if ctx.Err() != nil {
		return // shutting down
	}
	if !h.report(err, cfg, r.now()) {
		return
	}
	healthy := err == nil
	if healthy {
		r.logger.Info("provider healthy again", "provider", name)
	} else {
		r.logger.Warn("provider unhealthy, taking it out of rotation", "provider", name, "error", err)
	}
	if r.observer != nil {
		r.observer.ObserveHealth(name, healthy)
	}
}

// Status is a snapshot of routing state for the admin API.
type Status struct {
	Providers []ProviderStatus `json:"providers"`
	Models    []ModelStatus    `json:"models"`
}

// ProviderStatus is the health of one provider and the breakers of its models.
type ProviderStatus struct {
	Name        string          `json:"name"`
	Healthy     bool            `json:"healthy"`
	LastChecked *time.Time      `json:"last_checked,omitempty"`
	LastError   string          `json:"last_error,omitempty"`
	Breakers    []BreakerStatus `json:"breakers"`
}

// BreakerStatus is the breaker of one provider model.
type BreakerStatus struct {
	Model string `json:"model"`
	Snapshot
}

// ModelStatus describes how an alias routes.
type ModelStatus struct {
	Name     string         `json:"name"`
	Strategy string         `json:"strategy"`
	Targets  []TargetStatus `json:"targets"`
}

// TargetStatus is one target of an alias.
type TargetStatus struct {
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Weight    int    `json:"weight"`
	Available bool   `json:"available"`
	// Recent averages of successful attempts, when known: whole completions,
	// and time to open a stream.
	LatencyMS    *float64 `json:"latency_ms,omitempty"`
	StreamOpenMS *float64 `json:"stream_open_ms,omitempty"`
}

// Status returns the current routing state.
func (r *Router) Status() Status {
	now := r.now()
	var st Status
	byProvider := map[string]*ProviderStatus{}
	for name, up := range r.upstreams {
		up.health.mu.Lock()
		ps := &ProviderStatus{Name: name, Healthy: up.health.healthy, LastError: up.health.lastErr, Breakers: []BreakerStatus{}}
		if !up.health.checked.IsZero() {
			t := up.health.checked.UTC()
			ps.LastChecked = &t
		}
		up.health.mu.Unlock()
		byProvider[name] = ps
	}
	r.mu.Lock()
	for key, b := range r.breakers {
		name, model, _ := strings.Cut(key, "/")
		if ps, ok := byProvider[name]; ok {
			ps.Breakers = append(ps.Breakers, BreakerStatus{Model: model, Snapshot: b.Snapshot()})
		}
	}
	r.mu.Unlock()
	for _, ps := range byProvider {
		sort.Slice(ps.Breakers, func(i, j int) bool { return ps.Breakers[i].Model < ps.Breakers[j].Model })
		st.Providers = append(st.Providers, *ps)
	}
	sort.Slice(st.Providers, func(i, j int) bool { return st.Providers[i].Name < st.Providers[j].Name })

	for _, name := range r.Models() {
		rt := r.routes[name]
		ms := ModelStatus{Name: name, Strategy: rt.strategy}
		for _, t := range rt.targets {
			ts := TargetStatus{Provider: t.up.p.Name(), Model: t.model, Weight: t.weight, Available: r.available(t)}
			ts.LatencyMS = millis(t.latency.get(now))
			ts.StreamOpenMS = millis(t.streamOpen.get(now))
			ms.Targets = append(ms.Targets, ts)
		}
		st.Models = append(st.Models, ms)
	}
	return st
}

func millis(d time.Duration, ok bool) *float64 {
	if !ok {
		return nil
	}
	ms := float64(d.Microseconds()) / 1000
	return &ms
}
