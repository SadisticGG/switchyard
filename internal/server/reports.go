package server

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/SadisticGG/switchyard/internal/usage"
)

// Report endpoints back the admin UI. They read usage events, which are
// written in batches: the last second or so of traffic may be missing.

type totalsView struct {
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	CacheHits        int64   `json:"cache_hits"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	SavedUSD         float64 `json:"saved_usd"`
	LatencyP50Ms     float64 `json:"latency_p50_ms"`
	LatencyP95Ms     float64 `json:"latency_p95_ms"`
}

func totalsOf(t usage.Totals) totalsView {
	return totalsView{
		Requests: t.Requests, Errors: t.Errors, CacheHits: t.CacheHits,
		PromptTokens: t.PromptTokens, CompletionTokens: t.CompletionTokens,
		CostUSD: usage.MicrosToUSD(t.CostMicros), SavedUSD: usage.MicrosToUSD(t.SavedMicros),
		LatencyP50Ms: t.LatencyP50Ms, LatencyP95Ms: t.LatencyP95Ms,
	}
}

type bucketView struct {
	Start time.Time `json:"start"`
	totalsView
}

type groupView struct {
	Key string `json:"key"`
	totalsView
}

type requestView struct {
	ID               int64     `json:"id"`
	KeyID            string    `json:"key_id"`
	RequestID        string    `json:"request_id"`
	Model            string    `json:"model"`
	Provider         string    `json:"provider"`
	UpstreamModel    string    `json:"upstream_model"`
	Status           int       `json:"status"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	SavedUSD         float64   `json:"saved_usd"`
	LatencyMs        int64     `json:"latency_ms"`
	Streamed         bool      `json:"streamed"`
	Cache            string    `json:"cache"`
	CreatedAt        time.Time `json:"created_at"`
}

// reporter returns the usage store's report side, or writes 501.
func (s *Server) reporter(w http.ResponseWriter) (usage.Reporter, bool) {
	rep, ok := s.Usage.(usage.Reporter)
	if !ok {
		writeError(w, http.StatusNotImplemented, "server_error", "", "usage reports are not available with this storage")
	}
	return rep, ok
}

// parseQuery reads the shared filters: since and until (RFC 3339, default
// the last 24 hours), key_id, model, provider, cache (hit, miss), status=error.
func (s *Server) parseQuery(r *http.Request) (usage.Query, error) {
	v := r.URL.Query()
	q := usage.Query{
		KeyID:      v.Get("key_id"),
		Model:      v.Get("model"),
		Provider:   v.Get("provider"),
		Cache:      usage.CacheFilter(v.Get("cache")),
		OnlyErrors: v.Get("status") == "error",
	}
	if st := v.Get("status"); st != "" && st != "error" {
		return q, errors.New(`status must be "error"`)
	}
	q.Until = s.Now().UTC()
	if u := v.Get("until"); u != "" {
		t, err := time.Parse(time.RFC3339, u)
		if err != nil {
			return q, errors.New("until must be an RFC 3339 time")
		}
		q.Until = t.UTC()
	}
	q.Since = q.Until.Add(-24 * time.Hour)
	if sn := v.Get("since"); sn != "" {
		t, err := time.Parse(time.RFC3339, sn)
		if err != nil {
			return q, errors.New("since must be an RFC 3339 time")
		}
		q.Since = t.UTC()
	}
	return q, q.Validate()
}

// niceSteps are the bucket sizes an automatic step is rounded up to.
var niceSteps = []time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour,
	3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// autoStep picks the smallest nice step that gives at most about 60 buckets.
func autoStep(span time.Duration) time.Duration {
	for _, s := range niceSteps {
		if span/s <= 60 {
			return s
		}
	}
	return niceSteps[len(niceSteps)-1]
}

// badReport answers 400 for a query the client got wrong, 500 otherwise.
func (s *Server) badReport(w http.ResponseWriter, r *http.Request, err error) {
	var ce clientError
	if errors.Is(err, usage.ErrBadQuery) || errors.As(err, &ce) {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return
	}
	s.Logger.ErrorContext(r.Context(), "usage report", "error", err)
	writeError(w, http.StatusInternalServerError, "server_error", "", "could not load usage")
}

// clientError marks an error in the request's parameters.
type clientError struct{ error }

// handleUsageSummary serves GET /admin/usage/summary plus filters.
func (s *Server) handleUsageSummary(w http.ResponseWriter, r *http.Request) {
	rep, ok := s.reporter(w)
	if !ok {
		return
	}
	q, err := s.parseQuery(r)
	if err != nil {
		s.badReport(w, r, clientError{err})
		return
	}
	t, err := rep.Total(r.Context(), q)
	if err != nil {
		s.badReport(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"since": q.Since, "until": q.Until, "totals": totalsOf(t)})
}

// handleUsageSeries serves GET /admin/usage/series?step=15m plus filters.
func (s *Server) handleUsageSeries(w http.ResponseWriter, r *http.Request) {
	rep, ok := s.reporter(w)
	if !ok {
		return
	}
	q, err := s.parseQuery(r)
	if err != nil {
		s.badReport(w, r, clientError{err})
		return
	}
	step := autoStep(q.Until.Sub(q.Since))
	if st := r.URL.Query().Get("step"); st != "" {
		if step, err = time.ParseDuration(st); err != nil {
			s.badReport(w, r, clientError{errors.New("step must be a duration such as 5m or 1h")})
			return
		}
	}
	// Align the buckets to the step so that charts refreshed a minute apart
	// show the same buckets, not ones shifted by a minute.
	q.Since = q.Since.Truncate(step)
	buckets, err := rep.Series(r.Context(), q, step)
	if err != nil {
		s.badReport(w, r, err)
		return
	}
	out := make([]bucketView, len(buckets))
	for i, b := range buckets {
		out[i] = bucketView{Start: b.Start, totalsView: totalsOf(b.Totals)}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"since": q.Since, "until": q.Until, "step_seconds": int(step.Seconds()), "buckets": out,
	})
}

// handleUsageBreakdown serves GET /admin/usage/breakdown?by=model|provider|key plus filters.
func (s *Server) handleUsageBreakdown(w http.ResponseWriter, r *http.Request) {
	rep, ok := s.reporter(w)
	if !ok {
		return
	}
	q, err := s.parseQuery(r)
	if err != nil {
		s.badReport(w, r, clientError{err})
		return
	}
	by := usage.Dimension(r.URL.Query().Get("by"))
	groups, err := rep.Breakdown(r.Context(), q, by)
	if err != nil {
		s.badReport(w, r, err)
		return
	}
	out := make([]groupView, len(groups))
	for i, g := range groups {
		out[i] = groupView{Key: g.Key, totalsView: totalsOf(g.Totals)}
	}
	writeJSON(w, http.StatusOK, map[string]any{"since": q.Since, "until": q.Until, "by": by, "groups": out})
}

// handleRequests serves GET /admin/requests?limit=50&before=<id> plus filters,
// newest first. next_before pages to older requests; it is null on the last page.
func (s *Server) handleRequests(w http.ResponseWriter, r *http.Request) {
	rep, ok := s.reporter(w)
	if !ok {
		return
	}
	q, err := s.parseQuery(r)
	if err != nil {
		s.badReport(w, r, clientError{err})
		return
	}
	limit, before := 50, int64(0)
	if l := r.URL.Query().Get("limit"); l != "" {
		if limit, err = strconv.Atoi(l); err != nil || limit < 1 || limit > usage.MaxEvents {
			s.badReport(w, r, clientError{errors.New("limit must be between 1 and 500")})
			return
		}
	}
	if b := r.URL.Query().Get("before"); b != "" {
		if before, err = strconv.ParseInt(b, 10, 64); err != nil || before < 1 {
			s.badReport(w, r, clientError{errors.New("before must be a request id")})
			return
		}
	}
	records, err := rep.Events(r.Context(), q, before, limit)
	if err != nil {
		s.badReport(w, r, err)
		return
	}
	out := make([]requestView, len(records))
	for i, rec := range records {
		out[i] = requestView{
			ID: rec.ID, KeyID: rec.KeyID, RequestID: rec.RequestID, Model: rec.Model,
			Provider: rec.Provider, UpstreamModel: rec.UpstreamModel, Status: rec.Status,
			PromptTokens: rec.PromptTokens, CompletionTokens: rec.CompletionTokens,
			CostUSD: usage.MicrosToUSD(rec.CostMicros), SavedUSD: usage.MicrosToUSD(rec.SavedMicros),
			LatencyMs: rec.Latency.Milliseconds(), Streamed: rec.Streamed, Cache: rec.Cache, CreatedAt: rec.CreatedAt,
		}
	}
	var next *int64
	if len(records) == limit {
		next = &records[len(records)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "next_before": next})
}
