package router

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/provider"
)

// clock is a fake time source. sleep advances it and records the delay.
type clock struct {
	mu     sync.Mutex
	t      time.Time
	sleeps []time.Duration
}

func newClock() *clock { return &clock{t: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *clock) sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	c.advance(d)
	return ctx.Err()
}

var (
	unavailable = &provider.Error{Provider: "x", StatusCode: http.StatusServiceUnavailable}
	throttled   = &provider.Error{Provider: "x", StatusCode: http.StatusTooManyRequests}
	testBreaker = config.CircuitBreaker{FailureThreshold: 3, OpenTimeout: 10 * time.Second, MaxOpenTimeout: 30 * time.Second}
)

// routeOf builds a router with one alias over the given providers.
func routeOf(t *testing.T, c *clock, m config.Model, ps ...*fakeProvider) (*Router, *recordingObserver) {
	t.Helper()
	providers := map[string]provider.Provider{}
	var pcs []config.Provider
	for _, p := range ps {
		providers[p.name] = p
		pcs = append(pcs, config.Provider{Name: p.name, CircuitBreaker: testBreaker})
		if !hasTarget(m, p.name) {
			m.Targets = append(m.Targets, config.Target{Provider: p.name, Model: p.name + "-model"})
		}
	}
	if m.Name == "" {
		m.Name = "alias"
	}
	obs := &recordingObserver{}
	r, err := New([]config.Model{m}, providers, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithProviderConfig(pcs), WithClock(c.now, c.sleep))
	if err != nil {
		t.Fatal(err)
	}
	return r.WithObserver(obs), obs
}

func hasTarget(m config.Model, name string) bool {
	for _, t := range m.Targets {
		if t.Provider == name {
			return true
		}
	}
	return false
}

func TestBreakerLifecycle(t *testing.T) {
	c := newClock()
	b := NewBreaker(testBreaker, c.now)
	var changes []string
	b.onChange = func(_, to BreakerState) { changes = append(changes, to.String()) }

	for range 2 {
		b.Failure()
	}
	b.Success() // a success resets the count: failures must be consecutive
	for range 2 {
		b.Failure()
	}
	if !b.Allow() {
		t.Fatal("2 consecutive failures must not open a breaker with threshold 3")
	}
	b.Failure()
	if b.Allow() || b.RetryAfter() != 10*time.Second {
		t.Fatalf("breaker should be open for 10s, state %v retry after %v", b.State(), b.RetryAfter())
	}

	c.advance(10 * time.Second)
	if b.State() != StateHalfOpen {
		t.Fatalf("state after the pause = %v", b.State())
	}
	if !b.Allow() || b.Allow() {
		t.Fatal("half-open admits exactly one probe")
	}
	b.Failure() // probe failed: open for twice as long
	if b.RetryAfter() != 20*time.Second {
		t.Fatalf("second open period = %v, want 20s", b.RetryAfter())
	}
	c.advance(20 * time.Second)
	b.Allow()
	b.Failure()
	if b.RetryAfter() != 30*time.Second {
		t.Fatalf("open period = %v, want the 30s cap", b.RetryAfter())
	}

	c.advance(30 * time.Second)
	b.Allow()
	b.Release() // a canceled probe says nothing: the next request may probe
	if !b.Allow() {
		t.Fatal("released probe slot should be free again")
	}
	b.Success()
	if b.State() != StateClosed {
		t.Fatalf("state after a good probe = %v", b.State())
	}
	b.Trip()
	if b.RetryAfter() != 10*time.Second {
		t.Fatalf("after closing the open period resets, got %v", b.RetryAfter())
	}
	want := "open,half_open,open,half_open,open,half_open,closed,open"
	if got := strings.Join(changes, ","); got != want {
		t.Errorf("transitions = %s\nwant          %s", got, want)
	}

	off := NewBreaker(config.CircuitBreaker{Disabled: true}, c.now)
	for range 100 {
		off.Failure()
	}
	if !off.Allow() {
		t.Error("a disabled breaker never opens")
	}
}

// A failing primary trips its breaker; from then on the gateway goes straight
// to the fallback, and after the pause one probe brings the primary back.
func TestBreakerShortCircuitsFailingTarget(t *testing.T) {
	c := newClock()
	down := true
	a := &fakeProvider{name: "a", fn: func(context.Context, int) error {
		if down {
			return unavailable
		}
		return nil
	}}
	b := &fakeProvider{name: "b"}
	r, obs := routeOf(t, c, config.Model{}, a, b)

	for range 10 {
		if _, tgt, err := r.Complete(context.Background(), req("alias")); err != nil || tgt.Provider.Name() != "b" {
			t.Fatalf("served by %v, err %v", tgt.Provider, err)
		}
	}
	if len(a.calls) != 3 {
		t.Errorf("primary called %d times, want 3 before the breaker opened", len(a.calls))
	}
	if len(obs.skips) != 7 || obs.skips[0] != "a:circuit_open" {
		t.Errorf("skips = %v", obs.skips)
	}

	down = false
	c.advance(10 * time.Second)
	if _, tgt, _ := r.Complete(context.Background(), req("alias")); tgt.Provider.Name() != "a" {
		t.Fatalf("probe after the pause should go to the primary, went to %s", tgt.Provider.Name())
	}
	if got := strings.Join(obs.breakers, ","); got != "a/a-model:open,a/a-model:half_open,a/a-model:closed" {
		t.Errorf("breaker events = %s", got)
	}
}

func TestAllBreakersOpenFailsFast(t *testing.T) {
	c := newClock()
	a := &fakeProvider{name: "a", err: unavailable}
	b := &fakeProvider{name: "b", err: unavailable}
	r, _ := routeOf(t, c, config.Model{}, a, b)

	for range 3 {
		_, _, _ = r.Complete(context.Background(), req("alias"))
	}
	c.advance(4 * time.Second)
	_, _, err := r.Complete(context.Background(), req("alias"))
	var ue *UnavailableError
	if !errors.As(err, &ue) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want UnavailableError", err)
	}
	if ue.RetryAfter != 6*time.Second {
		t.Errorf("RetryAfter = %v, want 6s", ue.RetryAfter)
	}
	if len(a.calls) != 3 || len(b.calls) != 3 {
		t.Errorf("calls a=%d b=%d: nothing may be sent while both are open", len(a.calls), len(b.calls))
	}
}

func TestRetrySameTargetWithBackoff(t *testing.T) {
	c := newClock()
	a := &fakeProvider{name: "a", fn: func(_ context.Context, n int) error {
		if n < 3 {
			return unavailable
		}
		return nil
	}}
	b := &fakeProvider{name: "b"}
	m := config.Model{Retry: config.Retry{MaxAttempts: 3, InitialBackoff: 100 * time.Millisecond, MaxBackoff: 150 * time.Millisecond}}
	r, obs := routeOf(t, c, m, a, b)
	r.randIntN = func(n int) int { return n - 1 } // the top of the jitter range

	if _, tgt, err := r.Complete(context.Background(), req("alias")); err != nil || tgt.Provider.Name() != "a" {
		t.Fatalf("served by %v, err %v", tgt.Provider, err)
	}
	if len(b.calls) != 0 || len(obs.retries) != 2 {
		t.Errorf("b calls %d, retries %v", len(b.calls), obs.retries)
	}
	if want := []time.Duration{100 * time.Millisecond, 150 * time.Millisecond}; !equalDurations(c.sleeps, want) {
		t.Errorf("backoffs = %v, want %v (doubling, capped)", c.sleeps, want)
	}
}

// 429 means "slow down": move to the next target instead of retrying.
func TestNoRetryOnThrottling(t *testing.T) {
	c := newClock()
	a := &fakeProvider{name: "a", err: throttled}
	b := &fakeProvider{name: "b"}
	r, _ := routeOf(t, c, config.Model{Retry: config.Retry{MaxAttempts: 3}}, a, b)

	if _, tgt, _ := r.Complete(context.Background(), req("alias")); tgt.Provider.Name() != "b" || len(a.calls) != 1 {
		t.Fatalf("served by %s after %d calls to a", tgt.Provider.Name(), len(a.calls))
	}
}

func TestAttemptTimeoutFallsBack(t *testing.T) {
	a := &fakeProvider{name: "a", fn: func(ctx context.Context, _ int) error {
		<-ctx.Done()
		return &provider.Error{Provider: "a", Err: ctx.Err()}
	}}
	b := &fakeProvider{name: "b"}
	m := config.Model{Targets: []config.Target{
		{Provider: "a", Model: "a-model", Timeout: 20 * time.Millisecond},
		{Provider: "b", Model: "b-model"},
	}}
	providers := map[string]provider.Provider{"a": a, "b": b}
	m.Name = "alias"
	r, err := New([]config.Model{m}, providers, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	for _, stream := range []bool{false, true} {
		var tgt Target
		if stream {
			_, tgt, err = r.Stream(context.Background(), req("alias"))
		} else {
			_, tgt, err = r.Complete(context.Background(), req("alias"))
		}
		if err != nil || tgt.Provider.Name() != "b" {
			t.Fatalf("stream=%v: served by %v, err %v", stream, tgt.Provider, err)
		}
	}
	a.fn = nil
	a.err = nil
	_, _, err = r.Complete(context.Background(), req("a/a-model"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestTimeoutErrorIsRetryable(t *testing.T) {
	a := &fakeProvider{name: "a", fn: func(ctx context.Context, _ int) error {
		<-ctx.Done()
		return &provider.Error{Provider: "a", Err: ctx.Err()}
	}}
	m := config.Model{Name: "alias", Targets: []config.Target{{Provider: "a", Model: "m", Timeout: 10 * time.Millisecond}}}
	r, err := New([]config.Model{m}, map[string]provider.Provider{"a": a}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = r.Complete(context.Background(), req("alias"))
	if !provider.IsRetryable(err) || !strings.Contains(err.Error(), "no response within 10ms") {
		t.Fatalf("err = %v", err)
	}
}

func TestWeightedSpreadsTraffic(t *testing.T) {
	c := newClock()
	a, b := &fakeProvider{name: "a"}, &fakeProvider{name: "b"}
	m := config.Model{Strategy: config.StrategyWeighted, Targets: []config.Target{
		{Provider: "a", Model: "a-model", Weight: 3},
		{Provider: "b", Model: "b-model", Weight: 1},
	}}
	r, _ := routeOf(t, c, m, a, b)
	i := 0
	r.randIntN = func(n int) int { i++; return i % n } // walks the whole range evenly

	for range 400 {
		if _, _, err := r.Complete(context.Background(), req("alias")); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.calls) != 300 || len(b.calls) != 100 {
		t.Errorf("a=%d b=%d, want 300/100", len(a.calls), len(b.calls))
	}

	// An open breaker's share goes to the others, without a failed hop first.
	r.breaker(r.upstreams["a"], "a-model").Trip()
	before := len(a.calls)
	for range 40 {
		_, _, _ = r.Complete(context.Background(), req("alias"))
	}
	if len(a.calls) != before || len(b.calls) != 140 {
		t.Errorf("with a open: a=%d b=%d", len(a.calls)-before, len(b.calls)-100)
	}
}

func TestLatencyPrefersFastest(t *testing.T) {
	c := newClock()
	cost := map[string]time.Duration{"a": 300 * time.Millisecond, "b": 50 * time.Millisecond}
	mk := func(name string) *fakeProvider {
		return &fakeProvider{name: name, fn: func(context.Context, int) error { c.advance(cost[name]); return nil }}
	}
	a, b := mk("a"), mk("b")
	r, _ := routeOf(t, c, config.Model{Strategy: config.StrategyLatency}, a, b)

	served := func() string {
		_, tgt, err := r.Complete(context.Background(), req("alias"))
		if err != nil {
			t.Fatal(err)
		}
		return tgt.Provider.Name()
	}
	var got []string
	for range 5 {
		got = append(got, served())
	}
	// Both unknown: config order. Then b is unknown and measured. Then b wins.
	if s := strings.Join(got, ""); s != "abbbb" {
		t.Errorf("served by %s, want abbbb", s)
	}

	// b slows down; its average crosses a's within a few requests.
	cost["b"] = 2 * time.Second
	got = got[:0]
	for range 5 {
		got = append(got, served())
	}
	if s := strings.Join(got, ""); !strings.HasSuffix(s, "a") {
		t.Errorf("after b slowed down: %s, want it to move to a", s)
	}

	// A stale figure counts as unknown, so the loser gets re-measured.
	cost["b"] = 50 * time.Millisecond
	c.advance(2 * time.Minute)
	if s := served() + served(); s != "ab" {
		t.Errorf("after both went stale: %s", s)
	}
}

// Opening a stream is quick even on a slow provider; it must not make that
// provider look fast for completions.
func TestLatencyKeepsStreamsApart(t *testing.T) {
	c := newClock()
	cost := map[string]time.Duration{"a": 300 * time.Millisecond, "b": 50 * time.Millisecond}
	streaming := false
	mk := func(name string) *fakeProvider {
		return &fakeProvider{name: name, fn: func(context.Context, int) error {
			if streaming {
				c.advance(time.Millisecond)
			} else {
				c.advance(cost[name])
			}
			return nil
		}}
	}
	a, b := mk("a"), mk("b")
	r, _ := routeOf(t, c, config.Model{Strategy: config.StrategyLatency}, a, b)
	complete := func() string {
		_, tgt, _ := r.Complete(context.Background(), req("alias"))
		return tgt.Provider.Name()
	}
	complete()
	complete() // both measured: a 300ms, b 50ms

	streaming = true
	sreq := req("alias")
	sreq.Stream = true
	for range 3 {
		_, _, _ = r.Stream(context.Background(), sreq)
	}
	streaming = false
	if got := complete(); got != "b" {
		t.Errorf("completion went to %s; stream timings leaked into completion latency", got)
	}
	st := r.Status().Models[0].Targets
	if st[0].LatencyMS == nil || *st[0].LatencyMS != 300 || st[0].StreamOpenMS == nil || *st[0].StreamOpenMS != 1 {
		t.Errorf("status of a = latency %v, stream open %v", st[0].LatencyMS, st[0].StreamOpenMS)
	}
}

type fakePinger struct{ err error }

func (p *fakePinger) Ping(context.Context) error { return p.err }

func TestHealthChecksTakeProviderOutOfRotation(t *testing.T) {
	c := newClock()
	a, b := &fakeProvider{name: "a"}, &fakeProvider{name: "b"}
	r, obs := routeOf(t, c, config.Model{}, a, b)
	hc := config.HealthCheck{Timeout: time.Second, UnhealthyThreshold: 2, HealthyThreshold: 2}
	pa, pb := &fakePinger{err: errors.New("down")}, &fakePinger{}
	probe := func(name string, p *fakePinger) { r.probe(context.Background(), name, p, r.upstreams[name].health, hc) }

	probe("a", pa)
	if _, tgt, _ := r.Complete(context.Background(), req("alias")); tgt.Provider.Name() != "a" {
		t.Fatal("one failed probe must not take a provider out")
	}
	probe("a", pa)
	if _, tgt, _ := r.Complete(context.Background(), req("alias")); tgt.Provider.Name() != "b" {
		t.Fatal("two failed probes should take a out of rotation")
	}

	// Panic mode: if every provider looks unhealthy, trust none of the checks.
	pb.err = errors.New("down")
	probe("b", pb)
	probe("b", pb)
	if _, tgt, err := r.Complete(context.Background(), req("alias")); err != nil || tgt.Provider.Name() != "a" {
		t.Fatalf("all unhealthy: served by %v, err %v", tgt.Provider, err)
	}

	pa.err = nil
	probe("a", pa)
	probe("a", pa)
	if got := strings.Join(obs.health, ","); got != "a:false,b:false,a:true" {
		t.Errorf("health events = %s", got)
	}
	st := r.Status()
	if len(st.Providers) != 2 || !st.Providers[0].Healthy || st.Providers[1].Healthy || st.Providers[1].LastError != "down" {
		t.Errorf("status = %+v", st.Providers)
	}
}

// Addressing "provider/model" directly shares the breaker with the alias.
func TestDirectAddressSharesBreaker(t *testing.T) {
	c := newClock()
	a := &fakeProvider{name: "a", err: unavailable}
	b := &fakeProvider{name: "b"}
	r, _ := routeOf(t, c, config.Model{}, a, b)
	for range 3 {
		_, _, _ = r.Complete(context.Background(), req("a/a-model"))
	}
	if _, tgt, _ := r.Complete(context.Background(), req("alias")); tgt.Provider.Name() != "b" || len(a.calls) != 3 {
		t.Fatalf("alias went to %s with a called %d times", tgt.Provider.Name(), len(a.calls))
	}
	if _, _, err := r.Complete(context.Background(), req("a/a-model")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("direct request to an open target: %v", err)
	}
}

func equalDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
