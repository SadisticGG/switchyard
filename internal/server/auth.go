package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/telemetry"
)

type keyCtxKey struct{}

// keyFrom returns the authenticated key, or nil when auth is disabled.
func keyFrom(ctx context.Context) *keys.Key {
	k, _ := ctx.Value(keyCtxKey{}).(*keys.Key)
	return k
}

func bearerToken(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token = strings.TrimSpace(token)
	return token, ok && token != ""
}

// authenticate requires a valid, active gateway key when auth is enabled.
func (s *Server) authenticate(next http.Handler) http.Handler {
	if s.Keys == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret, ok := bearerToken(r)
		if !ok {
			s.Metrics.ObserveRejection(telemetry.RejectUnauthorized)
			writeError(w, http.StatusUnauthorized, "authentication_error", "missing_api_key",
				"missing API key: send it as 'Authorization: Bearer <key>'")
			return
		}
		key, err := s.Keys.Lookup(r.Context(), secret)
		switch {
		case errors.Is(err, keys.ErrNotFound):
			s.Metrics.ObserveRejection(telemetry.RejectUnauthorized)
			writeError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "invalid API key")
			return
		case err != nil:
			// Unlike limits, auth fails closed: we cannot tell who is calling.
			s.Logger.ErrorContext(r.Context(), "key lookup failed", "error", err)
			writeError(w, http.StatusServiceUnavailable, "server_error", "", "authentication temporarily unavailable")
			return
		case !key.Active():
			s.Metrics.ObserveRejection(telemetry.RejectUnauthorized)
			writeError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "API key has been revoked")
			return
		}

		if info := infoFrom(r.Context()); info != nil {
			info.keyID = key.ID
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyCtxKey{}, key)))
	})
}

// requireAdmin protects admin endpoints with a static token.
func (s *Server) requireAdmin(next http.HandlerFunc) http.Handler {
	want := []byte(s.AdminToken)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare([]byte(token), want) != 1 {
			writeError(w, http.StatusUnauthorized, "authentication_error", "invalid_admin_token", "invalid admin token")
			return
		}
		next(w, r)
	})
}
