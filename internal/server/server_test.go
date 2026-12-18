package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/cache"
	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/limits"
	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/router"
	"github.com/SadisticGG/switchyard/internal/telemetry"
	"github.com/SadisticGG/switchyard/internal/usage"
)

const adminToken = "test-admin-token"

type testEnv struct {
	srv      *httptest.Server
	usage    *usage.MemoryStore
	recorder *usage.Recorder
	cache    *cache.Cache
	active   *sync.WaitGroup // requests still inside a handler
}

// settle waits for background cache writes. A handler may still be storing
// its stream after the client read [DONE], so wait for the handlers first:
// Close must not start waiting while a write is being added.
func (e *testEnv) settle(t *testing.T) {
	t.Helper()
	e.active.Wait()
	if err := e.cache.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// flush waits until all recorded events reached the usage store.
// A client can see the end of a stream before the handler has returned and
// recorded the request, so first wait for handlers to finish.
func (e *testEnv) flush(t *testing.T) {
	t.Helper()
	e.active.Wait()
	if err := e.recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// newTestEnv wires the real router and mock providers:
// "demo" tries a provider that always returns 503, then a healthy one.
func newTestEnv(t *testing.T, auth bool, configure ...func(*Options)) *testEnv {
	t.Helper()
	providers := map[string]provider.Provider{
		"flaky":  provider.NewMock("flaky", 0, http.StatusServiceUnavailable),
		"steady": provider.NewMock("steady", 0, 0),
		"broken": provider.NewMock("broken", 0, http.StatusBadRequest),
	}
	models := []config.Model{
		{Name: "demo", Targets: []config.Target{{Provider: "flaky", Model: "big"}, {Provider: "steady", Model: "small"}}},
		{Name: "down", Targets: []config.Target{{Provider: "flaky", Model: "big"}}},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt, err := router.New(models, providers, logger, router.WithDirectModels([]string{"broken/x"}))
	if err != nil {
		t.Fatal(err)
	}

	store := usage.NewMemoryStore()
	recorder := usage.NewRecorder(store, logger, usage.RecorderOptions{FlushInterval: 10 * time.Millisecond})
	opts := Options{
		Router:   rt,
		Logger:   logger,
		Usage:    store,
		Recorder: recorder,
		// $1 per token in and out, so costs are easy to assert.
		Pricing: usage.NewPricing([]config.Price{{Provider: "steady", Model: "small", Input: 1e6, Output: 1e6}}),
		Limiter: limits.NewMemoryRateLimiter(),
		Budget: limits.NewMemoryBudget(func(ctx context.Context, keyID string, since time.Time) (int64, error) {
			s, err := store.Summary(ctx, keyID, since)
			return s.CostMicros, err
		}),
	}
	if auth {
		ks := keys.NewMemoryStore()
		opts.Keys = keys.NewCache(ks, time.Minute)
		opts.KeyStore = ks
		opts.AdminToken = adminToken
	}
	for _, f := range configure {
		f(&opts)
	}
	active := &sync.WaitGroup{}
	h := New(opts)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Add(1)
		defer active.Done()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })
	return &testEnv{srv: srv, usage: store, recorder: recorder, cache: opts.Cache, active: active}
}

func do(t *testing.T, srv *httptest.Server, method, path, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func chat(t *testing.T, srv *httptest.Server, token, body string) *http.Response {
	t.Helper()
	return do(t, srv, http.MethodPost, "/v1/chat/completions", token, body)
}

func decode[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestChatCompletionWithFallback(t *testing.T) {
	env := newTestEnv(t, false)
	resp := chat(t, env.srv, "", `{"model":"demo","messages":[{"role":"user","content":"ping"}]}`)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get(HeaderProvider) != "steady" || resp.Header.Get(HeaderModel) != "small" {
		t.Errorf("served by %q/%q", resp.Header.Get(HeaderProvider), resp.Header.Get(HeaderModel))
	}
	if resp.Header.Get(HeaderRequestID) == "" {
		t.Error("missing request id")
	}
	got := decode[api.ChatResponse](t, resp)
	if !strings.Contains(got.Choices[0].Message.Content, "ping") {
		t.Errorf("content = %q", got.Choices[0].Message.Content)
	}
}

func readStream(t *testing.T, resp *http.Response) (text string, sawUsage, done bool) {
	t.Helper()
	var sb strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			return sb.String(), sawUsage, true
		}
		var c api.ChatChunk
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			t.Fatalf("bad chunk %q: %v", data, err)
		}
		if c.Usage != nil {
			sawUsage = true
		}
		if len(c.Choices) > 0 {
			sb.WriteString(c.Choices[0].Delta.Content)
		}
	}
	return sb.String(), sawUsage, false
}

func TestChatCompletionStream(t *testing.T) {
	env := newTestEnv(t, false)
	resp := chat(t, env.srv, "", `{"model":"demo","stream":true,"messages":[{"role":"user","content":"stream me"}]}`)

	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status = %d, content-type = %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	text, sawUsage, done := readStream(t, resp)
	if !done {
		t.Error("stream did not end with [DONE]")
	}
	if sawUsage {
		t.Error("usage chunk sent although the client did not ask for it")
	}
	if !strings.Contains(text, "stream me") {
		t.Errorf("streamed text = %q", text)
	}

	env.flush(t)
	events := env.usage.All()
	if len(events) != 1 || !events[0].Streamed || events[0].CompletionTokens == 0 {
		t.Errorf("streamed request not billed: %+v", events)
	}
}

func TestUsageRecordedWithCost(t *testing.T) {
	env := newTestEnv(t, false)
	chat(t, env.srv, "", `{"model":"demo","messages":[{"role":"user","content":"one two"}]}`)
	chat(t, env.srv, "", `{"model":"down","messages":[{"role":"user","content":"x"}]}`)
	env.flush(t)

	events := env.usage.All()
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	ok := events[0]
	// prompt "one two" = 2 tokens, reply "[steady] You said: one two" = 5 tokens, $1 each.
	if ok.Status != 200 || ok.Provider != "steady" || ok.PromptTokens != 2 || ok.CompletionTokens != 5 || ok.CostMicros != 7_000_000 {
		t.Errorf("success event = %+v", ok)
	}
	if ok.RequestID == "" || ok.Model != "demo" {
		t.Errorf("success event metadata = %+v", ok)
	}
	if failed := events[1]; failed.Status != http.StatusBadGateway || failed.CostMicros != 0 {
		t.Errorf("failed event = %+v", failed)
	}
}

func TestErrors(t *testing.T) {
	env := newTestEnv(t, false)
	tests := []struct {
		name, body string
		status     int
		code       string
	}{
		{"invalid json", `{`, http.StatusBadRequest, ""},
		{"missing model", `{"messages":[{"role":"user","content":"x"}]}`, http.StatusBadRequest, ""},
		{"unknown model", `{"model":"nope","messages":[{"role":"user","content":"x"}]}`, http.StatusNotFound, "model_not_found"},
		{"all targets down", `{"model":"down","messages":[{"role":"user","content":"x"}]}`, http.StatusBadGateway, ""},
		{"upstream rejects request", `{"model":"broken/x","messages":[{"role":"user","content":"x"}]}`, http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := chat(t, env.srv, "", tt.body)
			if resp.StatusCode != tt.status {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			e := decode[api.ErrorResponse](t, resp)
			if e.Error.Message == "" || e.Error.Code != tt.code {
				t.Errorf("error = %+v, want code %q", e.Error, tt.code)
			}
		})
	}
}

func TestModelsAndHealth(t *testing.T) {
	env := newTestEnv(t, false)

	list := decode[api.ModelList](t, do(t, env.srv, http.MethodGet, "/v1/models", "", ""))
	if len(list.Data) != 2 || list.Data[0].ID != "demo" {
		t.Errorf("models = %+v", list.Data)
	}
	if resp := do(t, env.srv, http.MethodGet, "/healthz", "", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("healthz = %d", resp.StatusCode)
	}
	if resp := do(t, env.srv, http.MethodGet, "/v1/chat/completions", "", ""); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET chat completions = %d, want 405", resp.StatusCode)
	}
	if resp := do(t, env.srv, http.MethodGet, "/admin/keys", adminToken, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("admin API must not exist without auth, got %d", resp.StatusCode)
	}
}

// createKey uses the admin API and returns the key's id and secret.
func createKey(t *testing.T, env *testEnv, body string) (id, secret string) {
	t.Helper()
	resp := do(t, env.srv, http.MethodPost, "/admin/keys", adminToken, body)
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create key: %d %s", resp.StatusCode, b)
	}
	v := decode[keyView](t, resp)
	if !strings.HasPrefix(v.Secret, keys.SecretPrefix) || !strings.HasPrefix(v.Secret, v.Prefix) {
		t.Fatalf("bad secret %q / prefix %q", v.Secret, v.Prefix)
	}
	return v.ID, v.Secret
}

const hello = `{"model":"demo","messages":[{"role":"user","content":"hi"}]}`

func TestAuthentication(t *testing.T) {
	env := newTestEnv(t, true)
	_, secret := createKey(t, env, `{"name":"ci"}`)

	tests := []struct {
		name, token string
		status      int
		code        string
	}{
		{"no key", "", http.StatusUnauthorized, "missing_api_key"},
		{"wrong key", "sy-nope", http.StatusUnauthorized, "invalid_api_key"},
		{"admin token is not an API key", adminToken, http.StatusUnauthorized, "invalid_api_key"},
		{"valid key", secret, http.StatusOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := chat(t, env.srv, tt.token, hello)
			if resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			if tt.code != "" {
				if e := decode[api.ErrorResponse](t, resp); e.Error.Code != tt.code {
					t.Errorf("code = %q, want %q", e.Error.Code, tt.code)
				}
			}
		})
	}
}

func TestAdminRequiresToken(t *testing.T) {
	env := newTestEnv(t, true)
	for _, token := range []string{"", "wrong"} {
		if resp := do(t, env.srv, http.MethodGet, "/admin/keys", token, ""); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: status = %d", token, resp.StatusCode)
		}
	}
	if resp := do(t, env.srv, http.MethodPost, "/admin/keys", adminToken, `{"name":""}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("empty name: status = %d", resp.StatusCode)
	}
	if resp := do(t, env.srv, http.MethodPost, "/admin/keys", adminToken, `{"name":"x","rpm":5}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown field: status = %d", resp.StatusCode)
	}
}

func TestRevokedKeyIsRejected(t *testing.T) {
	env := newTestEnv(t, true)
	id, secret := createKey(t, env, `{"name":"temp"}`)

	if resp := chat(t, env.srv, secret, hello); resp.StatusCode != http.StatusOK {
		t.Fatalf("before revoke: %d", resp.StatusCode)
	}
	if resp := do(t, env.srv, http.MethodDelete, "/admin/keys/"+id, adminToken, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	// The key was cached by the first request; revocation must still apply at once.
	if resp := chat(t, env.srv, secret, hello); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("after revoke: %d", resp.StatusCode)
	}
	if resp := do(t, env.srv, http.MethodDelete, "/admin/keys/key_missing", adminToken, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("revoke unknown: %d", resp.StatusCode)
	}

	list := decode[map[string][]keyView](t, do(t, env.srv, http.MethodGet, "/admin/keys", adminToken, ""))
	if len(list["data"]) != 1 || list["data"][0].RevokedAt == nil || list["data"][0].Secret != "" {
		t.Errorf("list = %+v", list)
	}
}

func TestAllowedModels(t *testing.T) {
	env := newTestEnv(t, true)
	_, secret := createKey(t, env, `{"name":"limited","allowed_models":["demo"]}`)

	if resp := chat(t, env.srv, secret, hello); resp.StatusCode != http.StatusOK {
		t.Errorf("allowed model: %d", resp.StatusCode)
	}
	resp := chat(t, env.srv, secret, `{"model":"steady/small","messages":[{"role":"user","content":"x"}]}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("other model: %d", resp.StatusCode)
	}

	list := decode[api.ModelList](t, do(t, env.srv, http.MethodGet, "/v1/models", secret, ""))
	if len(list.Data) != 1 || list.Data[0].ID != "demo" {
		t.Errorf("models visible to key = %+v", list.Data)
	}
}

func TestRateLimit(t *testing.T) {
	env := newTestEnv(t, true)
	_, secret := createKey(t, env, `{"name":"slow","rpm_limit":2}`)

	for i := range 2 {
		if resp := chat(t, env.srv, secret, hello); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
	}
	resp := chat(t, env.srv, secret, hello)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("third request: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if e := decode[api.ErrorResponse](t, resp); e.Error.Code != "rate_limit_exceeded" {
		t.Errorf("code = %q", e.Error.Code)
	}
}

func TestBudget(t *testing.T) {
	env := newTestEnv(t, true)
	// Each "hi" request costs $5 (1 prompt + 4 completion tokens at $1).
	id, secret := createKey(t, env, `{"name":"capped","monthly_budget_usd":8}`)

	for i := range 2 { // $0 → $5 → $10: both allowed, the second overshoots
		if resp := chat(t, env.srv, secret, hello); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
	}
	resp := chat(t, env.srv, secret, hello)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over budget: %d", resp.StatusCode)
	}
	if e := decode[api.ErrorResponse](t, resp); e.Error.Code != "budget_exceeded" {
		t.Errorf("code = %q", e.Error.Code)
	}

	env.flush(t)
	u := decode[usageView](t, do(t, env.srv, http.MethodGet, "/admin/keys/"+id+"/usage", adminToken, ""))
	if u.Requests != 2 || u.CostUSD != 10 || u.MonthlyBudgetUSD == nil || *u.MonthlyBudgetUSD != 8 {
		t.Errorf("usage = %+v", u)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	metrics := telemetry.NewMetrics("test")
	rt, err := router.New([]config.Model{{Name: "demo", Targets: []config.Target{
		{Provider: "flaky", Model: "big"}, {Provider: "steady", Model: "small"},
	}}}, map[string]provider.Provider{
		"flaky":  provider.NewMock("flaky", 0, http.StatusServiceUnavailable),
		"steady": provider.NewMock("steady", 0, 0),
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	rt.WithObserver(metrics)
	ks := keys.NewMemoryStore()
	srv := httptest.NewServer(New(Options{
		Router: rt, Logger: logger, Metrics: metrics, MetricsPath: "/metrics",
		Keys: keys.NewCache(ks, time.Minute), KeyStore: ks, AdminToken: adminToken,
		Pricing: usage.NewPricing([]config.Price{{Provider: "steady", Model: "small", Input: 1e6, Output: 1e6}}),
	}))
	t.Cleanup(srv.Close)
	env := &testEnv{srv: srv}
	_, secret := createKey(t, env, `{"name":"m"}`)

	chat(t, srv, secret, hello)
	chat(t, srv, secret, `{"model":"demo","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	chat(t, srv, "", hello) // rejected: no key

	resp := do(t, srv, http.MethodGet, "/metrics", "", "")
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	for _, want := range []string{
		`switchyard_http_requests_total{route="POST /v1/chat/completions",status="200"} 2`,
		`switchyard_http_requests_total{route="POST /v1/chat/completions",status="401"} 1`,
		`switchyard_upstream_attempts_total{outcome="retryable_error",provider="flaky"} 2`,
		`switchyard_fallbacks_total{from_provider="flaky",model="demo"} 2`,
		`switchyard_time_to_first_token_seconds_count{provider="steady"} 1`,
		`switchyard_tokens_total{model="small",provider="steady",type="completion"} 8`,
		`switchyard_cost_usd_total{model="small",provider="steady"} 10`,
		`switchyard_rejections_total{reason="unauthorized"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics are missing %q", want)
		}
	}
}

func TestReadiness(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt, _ := router.New(nil, nil, logger)
	healthy := func(context.Context) error { return nil }
	broken := func(context.Context) error { return errors.New("connection refused") }

	for _, tt := range []struct {
		name   string
		checks map[string]func(context.Context) error
		status int
	}{
		{"no dependencies", nil, http.StatusOK},
		{"all healthy", map[string]func(context.Context) error{"postgres": healthy, "redis": healthy}, http.StatusOK},
		{"redis down", map[string]func(context.Context) error{"postgres": healthy, "redis": broken}, http.StatusServiceUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(New(Options{Router: rt, Logger: logger, ReadyChecks: tt.checks}))
			defer srv.Close()
			resp := do(t, srv, http.MethodGet, "/readyz", "", "")
			if resp.StatusCode != tt.status {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			got := decode[struct {
				Checks map[string]string `json:"checks"`
			}](t, resp)
			if tt.status != http.StatusOK && got.Checks["redis"] != "unavailable" {
				t.Errorf("checks = %v", got.Checks)
			}
		})
	}
}

// Once the only provider's breaker is open the gateway answers 503 with
// Retry-After without calling upstream, and the admin API shows why.
func TestOpenBreakerReturns503(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt, err := router.New([]config.Model{{Name: "demo", Targets: []config.Target{{Provider: "down", Model: "m"}}}},
		map[string]provider.Provider{"down": provider.NewMock("down", 0, http.StatusServiceUnavailable)}, logger,
		router.WithProviderConfig([]config.Provider{{Name: "down", CircuitBreaker: config.CircuitBreaker{
			FailureThreshold: 2, OpenTimeout: 30 * time.Second, MaxOpenTimeout: time.Minute,
		}}}))
	if err != nil {
		t.Fatal(err)
	}
	ks := keys.NewMemoryStore()
	srv := httptest.NewServer(New(Options{Router: rt, Logger: logger, Keys: keys.NewCache(ks, time.Minute), KeyStore: ks, AdminToken: adminToken}))
	t.Cleanup(srv.Close)
	_, secret := createKey(t, &testEnv{srv: srv}, `{"name":"b"}`)
	body := `{"model":"demo","messages":[{"role":"user","content":"hi"}]}`

	for range 2 {
		if resp := chat(t, srv, secret, body); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("upstream failure = %d, want 502", resp.StatusCode)
		}
	}
	resp := chat(t, srv, secret, body)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "30" {
		t.Fatalf("open breaker = %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&e)
	if e.Error.Code != "no_available_provider" {
		t.Errorf("error code = %q", e.Error.Code)
	}

	resp = do(t, srv, http.MethodGet, "/admin/routing", adminToken, "")
	var st router.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if len(st.Providers) != 1 || len(st.Providers[0].Breakers) != 1 || st.Providers[0].Breakers[0].State != "open" ||
		len(st.Models) != 1 || st.Models[0].Strategy != "fallback" || st.Models[0].Targets[0].Available {
		t.Errorf("routing status = %+v", st)
	}
}
