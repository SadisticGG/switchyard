// Package server exposes the gateway over HTTP.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/cache"
	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/limits"
	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/router"
	"github.com/SadisticGG/switchyard/internal/telemetry"
	"github.com/SadisticGG/switchyard/internal/usage"
)

const maxBodyBytes = 10 << 20 // 10 MiB

// Response headers telling the client which target served the request.
const (
	HeaderProvider = "X-Switchyard-Provider"
	HeaderModel    = "X-Switchyard-Model"
	// HeaderCache is exact-hit, semantic-hit, miss or bypass when caching is on.
	HeaderCache           = "X-Switchyard-Cache"
	HeaderCacheSimilarity = "X-Switchyard-Cache-Similarity"
)

// cacheProvider labels time-to-first-token of answers replayed from the cache.
const cacheProvider = "cache"

// StatusClientClosed is logged when the client disconnects (nginx convention).
const StatusClientClosed = 499

// Options wires the server's dependencies. Only Router and Logger are required.
type Options struct {
	Router *router.Router
	Logger *slog.Logger

	// Keys enables authentication when non-nil.
	Keys *keys.Cache
	// KeyStore and AdminToken enable the admin API when both are set.
	KeyStore   keys.Store
	AdminToken string

	Limiter  limits.RateLimiter
	Budget   limits.Budget
	Usage    usage.Store     // read side, for admin reports
	Recorder *usage.Recorder // write side; nil disables usage recording
	Pricing  usage.Pricing

	// Cache serves repeated requests; nil disables caching.
	Cache *cache.Cache
	// CacheShared lets keys share cached answers instead of one cache per key.
	CacheShared bool

	// Metrics is optional. It is served here only if MetricsPath is set: the
	// numbers are not for clients, so they normally get their own listener.
	Metrics     *telemetry.Metrics
	MetricsPath string
	// ReadyChecks back GET /readyz, e.g. {"postgres": db.Ping}.
	ReadyChecks map[string]func(context.Context) error

	Now func() time.Time
}

// Server holds the HTTP handlers.
type Server struct {
	Options
}

// New returns the gateway's HTTP handler with middleware applied.
func New(o Options) http.Handler {
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Server{Options: o}

	mux := http.NewServeMux()
	mux.Handle("POST /v1/chat/completions", s.authenticate(http.HandlerFunc(s.handleChatCompletions)))
	mux.Handle("GET /v1/models", s.authenticate(http.HandlerFunc(s.handleModels)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("GET /readyz", s.handleReady)
	if o.Metrics != nil && o.MetricsPath != "" {
		mux.Handle("GET "+o.MetricsPath, o.Metrics.Handler())
	}
	if o.KeyStore != nil && o.AdminToken != "" {
		s.registerAdmin(mux)
	}

	h := requestID(observe(o.Logger, o.Metrics, recoverPanics(o.Logger, mux)))
	// Outermost: the server span covers everything and continues incoming traces.
	return otelhttp.NewHandler(h, "switchyard",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			return r.Method + " " + r.URL.Path
		}),
		otelhttp.WithFilter(func(r *http.Request) bool { // don't trace scrapes and probes
			return r.URL.Path != o.MetricsPath && r.URL.Path != "/healthz" && r.URL.Path != "/readyz"
		}),
	)
}

// handleReady reports whether dependencies answer. Liveness (/healthz) only
// says the process runs; readiness tells a load balancer to send traffic.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	status, checks := http.StatusOK, map[string]string{}
	for name, check := range s.ReadyChecks {
		if err := check(ctx); err != nil {
			// The endpoint is public: addresses and driver errors go to the log.
			s.Logger.WarnContext(r.Context(), "readiness check failed", "check", name, "error", err)
			status, checks[name] = http.StatusServiceUnavailable, "unavailable"
			continue
		}
		checks[name] = "ok"
	}
	writeJSON(w, status, map[string]any{"ready": status == http.StatusOK, "checks": checks})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	key := keyFrom(r.Context())
	list := api.ModelList{Object: "list", Data: []api.ModelInfo{}}
	for _, name := range s.Router.Models() {
		if key != nil && !key.Allows(name) {
			continue
		}
		list.Data = append(list.Data, api.ModelInfo{ID: name, Object: "model", OwnedBy: "switchyard"})
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	start := s.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "", "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request_error", "", "could not read request body")
		return
	}
	req, err := api.ParseChatRequest(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return
	}

	key := keyFrom(r.Context())
	if key != nil && !s.enforceAccess(w, r, key, req) {
		return
	}
	rec := pending{key: key, model: req.Model, streamed: req.Stream, start: start}

	// The cache sits after the rate limit (a hit is still a request) and before
	// the budget check (a hit costs nothing, so it is served even when the
	// budget is spent).
	lookup := s.Cache.Lookup(r.Context(), s.cacheScope(key), req, cache.ParseMode(r.Header.Get("Cache-Control")))
	switch {
	case lookup != nil && lookup.Hit != nil:
		s.serveCached(w, r, req, rec, lookup)
		return
	case lookup != nil:
		w.Header().Set(HeaderCache, "miss")
	case s.Cache != nil:
		w.Header().Set(HeaderCache, "bypass")
	}

	if key != nil && !s.enforceBudget(w, r, key) {
		return
	}

	if req.Stream {
		s.stream(w, r, req, rec, lookup)
		return
	}

	resp, target, err := s.Router.Complete(r.Context(), req)
	if err != nil {
		status := s.writeRouteError(w, r, err)
		s.record(r.Context(), rec, target, status, abandonedUsage(req, status))
		return
	}
	used := resp.Usage
	if used == nil {
		var out api.OutputEstimator
		out.Add(resp.Body)
		used = api.FillUsage(nil, req.EstimatePromptTokens(), out.Tokens())
	}
	setTargetHeaders(w, target)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(resp.Body)
	s.Cache.Store(r.Context(), lookup, s.cacheEntry(resp.Body, target, used))
	s.record(r.Context(), rec, target, http.StatusOK, used)
}

// abandonedUsage is what a request costs when the client hung up before the
// answer: the provider was sent the prompt and may well bill for it.
// Requests that failed for any other reason cost nothing.
func abandonedUsage(req *api.ChatRequest, status int) *api.Usage {
	if status != StatusClientClosed {
		return nil
	}
	return api.FillUsage(nil, req.EstimatePromptTokens(), 0)
}

// cacheScope keeps each key's answers to itself unless sharing is enabled.
func (s *Server) cacheScope(key *keys.Key) string {
	if s.CacheShared || key == nil {
		return "global"
	}
	return "key:" + key.ID
}

func (s *Server) cacheEntry(body []byte, t router.Target, u *api.Usage) *cache.Entry {
	cost, _ := s.Pricing.Cost(t.Provider.Name(), t.Model, u)
	return &cache.Entry{
		Body: body, Provider: t.Provider.Name(), Model: t.Model,
		Usage: u, CostMicros: cost, CreatedAt: s.Now().UTC(),
	}
}

// serveCached answers from a cache hit, replaying it as a stream if asked to.
func (s *Server) serveCached(w http.ResponseWriter, r *http.Request, req *api.ChatRequest, rec pending, l *cache.Lookup) {
	e := l.Hit
	h := w.Header()
	h.Set(HeaderCache, l.Kind+"-hit")
	if l.Kind == cache.KindSemantic {
		h.Set(HeaderCacheSimilarity, strconv.FormatFloat(l.Similarity, 'f', 4, 64))
	}
	h.Set(HeaderProvider, e.Provider)
	h.Set(HeaderModel, e.Model)
	defer s.recordHit(r.Context(), rec, l)

	if !req.Stream {
		h.Set("Content-Type", "application/json")
		_, _ = w.Write(e.Body)
		return
	}
	chunks, _ := e.Chunks(req.WantsUsage()) // Lookup only returns replayable hits for streams
	rc := http.NewResponseController(w)
	setStreamHeaders(w)
	w.WriteHeader(http.StatusOK)
	for i, c := range chunks {
		if i == 0 {
			s.Metrics.ObserveTimeToFirstToken(cacheProvider, s.Now().Sub(rec.start))
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	_ = rc.Flush()
}

// enforceAccess applies the key's model allowlist and rate limit.
// It writes the rejection and returns false when the request must not proceed.
//
// If Redis or the database is unavailable the request is allowed (fail-open):
// an outage of the accounting path should not take LLM traffic down with it.
func (s *Server) enforceAccess(w http.ResponseWriter, r *http.Request, key *keys.Key, req *api.ChatRequest) bool {
	ctx := r.Context()
	if !key.Allows(req.Model) {
		s.Metrics.ObserveRejection(telemetry.RejectModelNotAllowed)
		writeError(w, http.StatusForbidden, "permission_error", "model_not_allowed",
			fmt.Sprintf("this API key may not use model %q", req.Model))
		return false
	}

	if key.RPMLimit != nil && s.Limiter != nil {
		d, err := s.Limiter.Allow(ctx, key.ID, *key.RPMLimit)
		switch {
		case err != nil:
			s.Logger.ErrorContext(ctx, "rate limiter unavailable, allowing request", "key_id", key.ID, "error", err)
		case !d.Allowed:
			s.Metrics.ObserveRejection(telemetry.RejectRateLimited)
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(d.RetryAfter.Seconds()))))
			writeError(w, http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded",
				fmt.Sprintf("rate limit of %d requests per minute exceeded", *key.RPMLimit))
			return false
		default:
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(*key.RPMLimit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(d.Remaining))
		}
	}
	return true
}

// enforceBudget rejects the request if the key's monthly budget is spent.
func (s *Server) enforceBudget(w http.ResponseWriter, r *http.Request, key *keys.Key) bool {
	ctx := r.Context()
	if key.MonthlyBudgetMicros != nil && s.Budget != nil {
		spent, err := s.Budget.Spent(ctx, key.ID)
		switch {
		case err != nil:
			s.Logger.ErrorContext(ctx, "budget check unavailable, allowing request", "key_id", key.ID, "error", err)
		case spent >= *key.MonthlyBudgetMicros:
			s.Metrics.ObserveRejection(telemetry.RejectBudgetExceeded)
			writeError(w, http.StatusTooManyRequests, "insufficient_quota", "budget_exceeded",
				fmt.Sprintf("monthly budget of $%.2f is exhausted", usage.MicrosToUSD(*key.MonthlyBudgetMicros)))
			return false
		}
	}
	return true
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, req *api.ChatRequest, rec pending, lookup *cache.Lookup) {
	ctx := r.Context()
	stream, target, err := s.Router.Stream(ctx, req)
	if err != nil {
		status := s.writeRouteError(w, r, err)
		s.record(ctx, rec, target, status, abandonedUsage(req, status))
		return
	}
	defer func() { _ = stream.Close() }()

	rc := http.NewResponseController(w)
	setTargetHeaders(w, target)
	setStreamHeaders(w)
	w.WriteHeader(http.StatusOK)

	var asm *cache.Assembler // rebuilds the answer so a streamed miss is cached too
	if lookup != nil {
		asm = cache.NewAssembler()
	}

	// Whatever happens, bill what the upstream reported. Usage arrives in the
	// last chunk, so a stream that was cut short is billed by estimate:
	// otherwise hanging up just before the end would make answers free.
	status, complete := http.StatusOK, false
	var out api.OutputEstimator
	defer func() {
		used := stream.Usage()
		if used == nil || !complete {
			used = api.FillUsage(used, req.EstimatePromptTokens(), out.Tokens())
		}
		s.record(ctx, rec, target, status, used)
	}()

	first := true
	for {
		chunk, err := stream.Recv()
		if err == nil && first {
			first = false
			s.Metrics.ObserveTimeToFirstToken(target.Provider.Name(), s.Now().Sub(rec.start))
		}
		if errors.Is(err, io.EOF) {
			complete = true
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			_ = rc.Flush()
			if asm != nil {
				if body, ok := asm.Result(stream.Usage()); ok {
					s.Cache.Store(ctx, lookup, s.cacheEntry(body, target, stream.Usage()))
				}
			}
			return
		}
		if err != nil {
			if ctx.Err() != nil {
				status = StatusClientClosed
				return
			}
			// Headers are already sent: report the error in-stream, as OpenAI does.
			status = http.StatusBadGateway
			s.Logger.ErrorContext(ctx, "stream interrupted", "provider", target.Provider.Name(), "error", err)
			payload, _ := json.Marshal(api.ErrorResponse{Error: api.ErrorBody{
				Message: clientMessage(err), Type: "upstream_error",
			}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			_ = rc.Flush()
			return
		}
		out.Add(chunk)
		if asm != nil {
			asm.Add(chunk)
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", chunk); err != nil {
			status = StatusClientClosed
			return
		}
		if err := rc.Flush(); err != nil {
			status = StatusClientClosed
			return
		}
	}
}

// pending holds what is known about a request before it is routed.
type pending struct {
	key      *keys.Key
	model    string
	streamed bool
	start    time.Time
}

// record computes the cost of a finished request, charges the key's budget
// and queues a usage event.
func (s *Server) record(ctx context.Context, p pending, t router.Target, status int, u *api.Usage) {
	ev := s.event(ctx, p, status)
	if t.Provider != nil {
		ev.Provider, ev.UpstreamModel = t.Provider.Name(), t.Model
	}
	if u != nil {
		ev.PromptTokens, ev.CompletionTokens = u.PromptTokens, u.CompletionTokens
		cost, priced := s.Pricing.Cost(ev.Provider, ev.UpstreamModel, u)
		if !priced {
			s.Logger.DebugContext(ctx, "no price configured", "provider", ev.Provider, "model", ev.UpstreamModel)
		}
		ev.CostMicros = cost
		s.Metrics.ObserveUsage(ev.Provider, ev.UpstreamModel, ev.PromptTokens, ev.CompletionTokens, cost)
	}
	if p.key != nil {
		if ev.CostMicros > 0 && s.Budget != nil {
			// The client may be gone; still charge the key.
			if err := s.Budget.Add(context.WithoutCancel(ctx), p.key.ID, ev.CostMicros); err != nil {
				s.Logger.ErrorContext(ctx, "charge budget", "key_id", p.key.ID, "error", err)
			}
		}
	}
	if s.Recorder != nil {
		s.Recorder.Record(ev)
	}
}

// writeRouteError maps router and provider errors to HTTP responses
// and returns the status that was sent.
func (s *Server) writeRouteError(w http.ResponseWriter, r *http.Request, err error) int {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return StatusClientClosed // nobody is listening
	}
	if errors.Is(err, router.ErrUnknownModel) {
		writeError(w, http.StatusNotFound, "invalid_request_error", "model_not_found", err.Error())
		return http.StatusNotFound
	}
	var ue *router.UnavailableError
	if errors.As(err, &ue) {
		// Nothing was sent upstream: every provider is short-circuited.
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(ue.RetryAfter.Seconds()))))
		s.Logger.WarnContext(r.Context(), "no available target", "model", ue.Model)
		writeError(w, http.StatusServiceUnavailable, "upstream_error", "no_available_provider", err.Error())
		return http.StatusServiceUnavailable
	}

	var pe *provider.Error
	if errors.As(err, &pe) {
		status := pe.StatusCode
		switch {
		case status == 0, status >= 500:
			status = http.StatusBadGateway
		case status == http.StatusUnauthorized, status == http.StatusForbidden:
			// The client authenticated fine with us; the gateway's upstream key is wrong.
			status = http.StatusBadGateway
		}
		s.Logger.WarnContext(r.Context(), "request failed", "error", err)
		writeError(w, status, "upstream_error", "", clientMessage(err))
		return status
	}

	s.Logger.ErrorContext(r.Context(), "unexpected error", "error", err)
	writeError(w, http.StatusInternalServerError, "server_error", "", "internal error")
	return http.StatusInternalServerError
}

// clientMessage says what a client may know about an upstream failure. Its own
// mistakes (4xx) are passed on; network errors, rejected credentials and 5xx
// bodies can name internal hosts or parts of a key and stay in the log.
func clientMessage(err error) string {
	var pe *provider.Error
	if !errors.As(err, &pe) {
		return "upstream error"
	}
	switch code := pe.StatusCode; {
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return pe.Provider + ": the provider rejected the gateway's credentials"
	case code >= 400 && code < 500:
		return pe.Error()
	case code != 0:
		return fmt.Sprintf("%s: status %d", pe.Provider, code)
	default:
		return pe.Provider + ": provider unavailable"
	}
}

// recordHit queues the usage event of a request served from the cache.
// The key is not charged; the event carries what the hit saved.
func (s *Server) recordHit(ctx context.Context, p pending, l *cache.Lookup) {
	e := l.Hit
	ev := s.event(ctx, p, http.StatusOK)
	ev.Provider, ev.UpstreamModel = e.Provider, e.Model
	if e.Usage != nil {
		ev.PromptTokens, ev.CompletionTokens = e.Usage.PromptTokens, e.Usage.CompletionTokens
	}
	ev.Cache, ev.SavedMicros = l.Kind, e.CostMicros
	s.Metrics.ObserveCacheSaving(l.Kind, e.CostMicros)
	if s.Recorder != nil {
		s.Recorder.Record(ev)
	}
}

func (s *Server) event(ctx context.Context, p pending, status int) usage.Event {
	ev := usage.Event{
		RequestID: RequestIDFrom(ctx),
		Model:     p.model,
		Status:    status,
		Latency:   s.Now().Sub(p.start),
		Streamed:  p.streamed,
		CreatedAt: p.start.UTC(),
	}
	if p.key != nil {
		ev.KeyID = p.key.ID
	}
	return ev
}

func setStreamHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // disable buffering in nginx-like proxies
}

func setTargetHeaders(w http.ResponseWriter, t router.Target) {
	w.Header().Set(HeaderProvider, t.Provider.Name())
	w.Header().Set(HeaderModel, t.Model)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, typ, code, msg string) {
	writeJSON(w, status, api.ErrorResponse{Error: api.ErrorBody{Message: msg, Type: typ, Code: code}})
}
