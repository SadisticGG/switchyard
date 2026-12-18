package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/usage"
)

func (s *Server) registerAdmin(mux *http.ServeMux) {
	mux.Handle("POST /admin/keys", s.requireAdmin(s.handleCreateKey))
	mux.Handle("GET /admin/keys", s.requireAdmin(s.handleListKeys))
	mux.Handle("GET /admin/keys/{id}", s.requireAdmin(s.handleGetKey))
	mux.Handle("DELETE /admin/keys/{id}", s.requireAdmin(s.handleRevokeKey))
	mux.Handle("GET /admin/keys/{id}/usage", s.requireAdmin(s.handleKeyUsage))
	mux.Handle("GET /admin/routing", s.requireAdmin(s.handleRouting))
	mux.Handle("GET /admin/usage/summary", s.requireAdmin(s.handleUsageSummary))
	mux.Handle("GET /admin/usage/series", s.requireAdmin(s.handleUsageSeries))
	mux.Handle("GET /admin/usage/breakdown", s.requireAdmin(s.handleUsageBreakdown))
	mux.Handle("GET /admin/requests", s.requireAdmin(s.handleRequests))
}

type createKeyRequest struct {
	Name             string   `json:"name"`
	AllowedModels    []string `json:"allowed_models"`
	MonthlyBudgetUSD *float64 `json:"monthly_budget_usd"`
	RPMLimit         *int     `json:"rpm_limit"`
}

type keyView struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Prefix           string     `json:"prefix"`
	AllowedModels    []string   `json:"allowed_models"`
	MonthlyBudgetUSD *float64   `json:"monthly_budget_usd"`
	RPMLimit         *int       `json:"rpm_limit"`
	CreatedAt        time.Time  `json:"created_at"`
	RevokedAt        *time.Time `json:"revoked_at"`
	// Secret is only returned once, when the key is created.
	Secret string `json:"secret,omitempty"`
}

func viewOf(k *keys.Key) keyView {
	v := keyView{
		ID:            k.ID,
		Name:          k.Name,
		Prefix:        k.Prefix,
		AllowedModels: k.AllowedModels,
		RPMLimit:      k.RPMLimit,
		CreatedAt:     k.CreatedAt,
		RevokedAt:     k.RevokedAt,
	}
	if v.AllowedModels == nil {
		v.AllowedModels = []string{}
	}
	if k.MonthlyBudgetMicros != nil {
		usd := usage.MicrosToUSD(*k.MonthlyBudgetMicros)
		v.MonthlyBudgetUSD = &usd
	}
	return v
}

func (req *createKeyRequest) validate() error {
	req.Name = strings.TrimSpace(req.Name)
	switch {
	case req.Name == "":
		return errors.New(`"name" is required`)
	case strings.ContainsFunc(req.Name, unicode.IsControl):
		return errors.New(`"name" must not contain control characters`)
	case len(req.Name) > 100:
		return errors.New(`"name" must be at most 100 characters`)
	case req.MonthlyBudgetUSD != nil && *req.MonthlyBudgetUSD < 0:
		return errors.New(`"monthly_budget_usd" must not be negative`)
	case req.RPMLimit != nil && *req.RPMLimit <= 0:
		return errors.New(`"rpm_limit" must be positive`)
	}
	for _, m := range req.AllowedModels {
		if strings.TrimSpace(m) == "" {
			return errors.New(`"allowed_models" must not contain empty names`)
		}
		if strings.ContainsFunc(m, unicode.IsControl) {
			return errors.New(`"allowed_models" must not contain control characters`)
		}
	}
	return nil
}

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var req createKeyRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "", fmt.Sprintf("invalid JSON body: %v", err))
		return
	}
	if err := req.validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return
	}

	secret, hash, err := keys.Generate()
	if err != nil {
		s.Logger.ErrorContext(r.Context(), "generate key", "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "", "internal error")
		return
	}
	k := &keys.Key{
		ID:            keys.NewID(),
		Name:          req.Name,
		Prefix:        keys.DisplayPrefix(secret),
		Hash:          hash,
		AllowedModels: req.AllowedModels,
		RPMLimit:      req.RPMLimit,
		CreatedAt:     s.Now().UTC().Truncate(time.Microsecond), // Postgres precision
	}
	if req.MonthlyBudgetUSD != nil {
		micros := usage.USDToMicros(*req.MonthlyBudgetUSD)
		k.MonthlyBudgetMicros = &micros
	}
	if err := s.KeyStore.CreateKey(r.Context(), k); err != nil {
		s.Logger.ErrorContext(r.Context(), "create key", "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "", "could not create key")
		return
	}

	s.Logger.InfoContext(r.Context(), "api key created", "key_id", k.ID, "name", k.Name)
	v := viewOf(k)
	v.Secret = secret
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handleListKeys(w http.ResponseWriter, r *http.Request) {
	list, err := s.KeyStore.ListKeys(r.Context())
	if err != nil {
		s.Logger.ErrorContext(r.Context(), "list keys", "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "", "could not list keys")
		return
	}
	views := make([]keyView, 0, len(list))
	for i := range list {
		views = append(views, viewOf(&list[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": views})
}

func (s *Server) handleGetKey(w http.ResponseWriter, r *http.Request) {
	k, ok := s.lookupKey(w, r)
	if ok {
		writeJSON(w, http.StatusOK, viewOf(k))
	}
}

func (s *Server) handleRevokeKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.KeyStore.RevokeKey(r.Context(), id, s.Now().UTC())
	switch {
	case errors.Is(err, keys.ErrNotFound):
		writeError(w, http.StatusNotFound, "invalid_request_error", "key_not_found", "key not found")
		return
	case err != nil:
		s.Logger.ErrorContext(r.Context(), "revoke key", "key_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "", "could not revoke key")
		return
	}
	if s.Keys != nil {
		s.Keys.Invalidate()
	}
	s.Logger.InfoContext(r.Context(), "api key revoked", "key_id", id)
	w.WriteHeader(http.StatusNoContent)
}

type usageView struct {
	KeyID            string    `json:"key_id"`
	PeriodStart      time.Time `json:"period_start"`
	Requests         int64     `json:"requests"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	CacheHits        int64     `json:"cache_hits"`
	SavedUSD         float64   `json:"saved_usd"` // what cache hits would have cost
	MonthlyBudgetUSD *float64  `json:"monthly_budget_usd"`
}

// handleKeyUsage reports the current month. Events are written in batches,
// so the last second or so of traffic may not be included yet.
func (s *Server) handleKeyUsage(w http.ResponseWriter, r *http.Request) {
	k, ok := s.lookupKey(w, r)
	if !ok {
		return
	}
	if s.Usage == nil {
		writeError(w, http.StatusNotImplemented, "server_error", "", "usage storage is not configured")
		return
	}
	since := usage.MonthStart(s.Now())
	sum, err := s.Usage.Summary(r.Context(), k.ID, since)
	if err != nil {
		s.Logger.ErrorContext(r.Context(), "usage summary", "key_id", k.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "", "could not load usage")
		return
	}
	writeJSON(w, http.StatusOK, usageView{
		KeyID:            k.ID,
		PeriodStart:      since,
		Requests:         sum.Requests,
		PromptTokens:     sum.PromptTokens,
		CompletionTokens: sum.CompletionTokens,
		CostUSD:          usage.MicrosToUSD(sum.CostMicros),
		CacheHits:        sum.CacheHits,
		SavedUSD:         usage.MicrosToUSD(sum.SavedMicros),
		MonthlyBudgetUSD: viewOf(k).MonthlyBudgetUSD,
	})
}

func (s *Server) lookupKey(w http.ResponseWriter, r *http.Request) (*keys.Key, bool) {
	id := r.PathValue("id")
	k, err := s.KeyStore.GetKey(r.Context(), id)
	switch {
	case errors.Is(err, keys.ErrNotFound):
		writeError(w, http.StatusNotFound, "invalid_request_error", "key_not_found", "key not found")
		return nil, false
	case err != nil:
		s.Logger.ErrorContext(r.Context(), "get key", "key_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "", "could not load key")
		return nil, false
	}
	return k, true
}

// handleRouting shows provider health, circuit breakers and how each alias routes.
func (s *Server) handleRouting(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Router.Status())
}
