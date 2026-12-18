package router

import (
	"sync"
	"time"

	"github.com/SadisticGG/switchyard/internal/config"
)

// BreakerState is the state of a circuit breaker.
type BreakerState int

// Breaker states. The numeric values are exported as a gauge.
const (
	StateClosed   BreakerState = iota // traffic flows
	StateHalfOpen                     // one probe request is allowed
	StateOpen                         // traffic is short-circuited
)

func (s BreakerState) String() string {
	switch s {
	case StateHalfOpen:
		return "half_open"
	case StateOpen:
		return "open"
	default:
		return "closed"
	}
}

// Breaker is a consecutive-failures circuit breaker, in the spirit of
// Envoy's outlier detection: simple to reason about and to explain in an
// incident review, unlike error-rate windows that need traffic to be meaningful.
type Breaker struct {
	cfg config.CircuitBreaker
	now func() time.Time

	mu        sync.Mutex
	state     BreakerState
	failures  int           // consecutive failures while closed
	openUntil time.Time     // when an open breaker turns half-open
	backoff   time.Duration // current open period
	probing   bool          // a half-open probe is in flight

	onChange func(from, to BreakerState)
}

// NewBreaker returns a closed breaker.
func NewBreaker(cfg config.CircuitBreaker, now func() time.Time) *Breaker {
	return &Breaker{cfg: cfg, now: now, backoff: cfg.OpenTimeout}
}

// Allow reports whether a request may be sent. In the half-open state it
// admits a single probe; the caller must then report its outcome.
func (b *Breaker) Allow() bool {
	if b.cfg.Disabled {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refresh()
	switch b.state {
	case StateClosed:
		return true
	case StateHalfOpen:
		if b.probing {
			return false
		}
		b.probing = true
		return true
	default:
		return false
	}
}

// RetryAfter is how long until an open breaker lets a probe through.
func (b *Breaker) RetryAfter() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != StateOpen {
		return 0
	}
	return max(b.openUntil.Sub(b.now()), 0)
}

// Success records a request the provider handled.
func (b *Breaker) Success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures, b.probing, b.backoff = 0, false, b.cfg.OpenTimeout
	b.set(StateClosed)
}

// Failure records a failure that says something about the provider's health.
func (b *Breaker) Failure() {
	if b.cfg.Disabled {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case StateHalfOpen:
		// The probe failed: stay away for twice as long.
		b.backoff = min(b.backoff*2, b.cfg.MaxOpenTimeout)
		b.open()
	case StateClosed:
		b.failures++
		if b.failures >= b.cfg.FailureThreshold {
			b.open()
		}
	}
}

// Release ends a probe whose outcome says nothing about health
// (the client went away, or the request itself was invalid).
func (b *Breaker) Release() {
	b.mu.Lock()
	b.probing = false
	b.mu.Unlock()
}

// Trip opens the breaker now, e.g. when a health check finds the provider down.
func (b *Breaker) Trip() {
	if b.cfg.Disabled {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != StateOpen {
		b.open()
	}
}

// Snapshot describes the breaker for status pages.
type Snapshot struct {
	State               string     `json:"state"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	OpenUntil           *time.Time `json:"open_until,omitempty"`
}

// Snapshot returns the current state.
func (b *Breaker) Snapshot() Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refresh()
	s := Snapshot{State: b.state.String(), ConsecutiveFailures: b.failures}
	if b.state == StateOpen {
		t := b.openUntil.UTC()
		s.OpenUntil = &t
	}
	return s
}

// State returns the current state. An open breaker whose pause is over
// reports half-open, so strategies may route a request to it as a probe.
func (b *Breaker) State() BreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refresh()
	return b.state
}

// refresh moves an open breaker whose pause is over to half-open.
func (b *Breaker) refresh() {
	if b.state == StateOpen && !b.now().Before(b.openUntil) {
		b.set(StateHalfOpen)
	}
}

func (b *Breaker) open() {
	b.failures, b.probing = 0, false
	b.openUntil = b.now().Add(b.backoff)
	b.set(StateOpen)
}

func (b *Breaker) set(to BreakerState) {
	if b.state == to {
		return
	}
	from := b.state
	b.state = to
	if b.onChange != nil {
		b.onChange(from, to)
	}
}
