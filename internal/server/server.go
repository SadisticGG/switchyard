// Package server exposes the gateway over HTTP.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/router"
)

const maxBodyBytes = 10 << 20 // 10 MiB

// Response headers telling the client which target served the request.
const (
	HeaderProvider = "X-Switchyard-Provider"
	HeaderModel    = "X-Switchyard-Model"
)

// Server holds the HTTP handlers.
type Server struct {
	router *router.Router
	logger *slog.Logger
}

// New returns the gateway's HTTP handler with middleware applied.
func New(rt *router.Router, logger *slog.Logger) http.Handler {
	s := &Server{router: rt, logger: logger}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})

	return requestID(logRequests(logger, recoverPanics(logger, mux)))
}

func (s *Server) handleModels(w http.ResponseWriter, _ *http.Request) {
	list := api.ModelList{Object: "list", Data: []api.ModelInfo{}}
	for _, name := range s.router.Models() {
		list.Data = append(list.Data, api.ModelInfo{ID: name, Object: "model", OwnedBy: "switchyard"})
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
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

	if req.Stream {
		s.stream(w, r, req)
		return
	}

	resp, target, err := s.router.Complete(r.Context(), req)
	if err != nil {
		s.writeRouteError(w, r, err)
		return
	}
	setTargetHeaders(w, target)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(resp.Body)
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, req *api.ChatRequest) {
	ctx := r.Context()
	stream, target, err := s.router.Stream(ctx, req)
	if err != nil {
		s.writeRouteError(w, r, err)
		return
	}
	defer stream.Close()

	rc := http.NewResponseController(w)
	setTargetHeaders(w, target)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // disable buffering in nginx-like proxies
	w.WriteHeader(http.StatusOK)

	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			_ = rc.Flush()
			return
		}
		if err != nil {
			if ctx.Err() != nil {
				return // client went away
			}
			// Headers are already sent: report the error in-stream, as OpenAI does.
			s.logger.ErrorContext(ctx, "stream interrupted", "provider", target.Provider.Name(), "error", err)
			payload, _ := json.Marshal(api.ErrorResponse{Error: api.ErrorBody{
				Message: err.Error(), Type: "upstream_error",
			}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			_ = rc.Flush()
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", chunk); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

// writeRouteError maps router and provider errors to HTTP responses.
func (s *Server) writeRouteError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return // client disconnected; nobody is listening
	}
	if errors.Is(err, router.ErrUnknownModel) {
		writeError(w, http.StatusNotFound, "invalid_request_error", "model_not_found", err.Error())
		return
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
		s.logger.WarnContext(r.Context(), "request failed", "error", err)
		writeError(w, status, "upstream_error", "", err.Error())
		return
	}

	s.logger.ErrorContext(r.Context(), "unexpected error", "error", err)
	writeError(w, http.StatusInternalServerError, "server_error", "", "internal error")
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
