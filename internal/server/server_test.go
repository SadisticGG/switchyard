package server

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SadisticGG/switchyard/internal/api"
	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/router"
)

// newTestServer wires the real router and mock providers:
// "demo" tries a provider that always returns 503, then a healthy one.
func newTestServer(t *testing.T) *httptest.Server {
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
	rt, err := router.New(models, providers, logger)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(rt, logger))
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, srv *httptest.Server, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestChatCompletionWithFallback(t *testing.T) {
	srv := newTestServer(t)
	resp := post(t, srv, `{"model":"demo","messages":[{"role":"user","content":"ping"}]}`)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get(HeaderProvider) != "steady" || resp.Header.Get(HeaderModel) != "small" {
		t.Errorf("served by %q/%q", resp.Header.Get(HeaderProvider), resp.Header.Get(HeaderModel))
	}
	if resp.Header.Get(HeaderRequestID) == "" {
		t.Error("missing request id")
	}
	var got api.ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Choices[0].Message.Content, "ping") {
		t.Errorf("content = %q", got.Choices[0].Message.Content)
	}
}

func TestChatCompletionStream(t *testing.T) {
	srv := newTestServer(t)
	resp := post(t, srv, `{"model":"demo","stream":true,"messages":[{"role":"user","content":"stream me"}]}`)

	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status = %d, content-type = %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	var (
		text strings.Builder
		done bool
	)
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			done = true
			break
		}
		var c api.ChatChunk
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			t.Fatalf("bad chunk %q: %v", data, err)
		}
		text.WriteString(c.Choices[0].Delta.Content)
	}
	if !done {
		t.Error("stream did not end with [DONE]")
	}
	if !strings.Contains(text.String(), "stream me") {
		t.Errorf("streamed text = %q", text.String())
	}
}

func TestErrors(t *testing.T) {
	srv := newTestServer(t)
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
			resp := post(t, srv, tt.body)
			if resp.StatusCode != tt.status {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			var e api.ErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&e); err != nil || e.Error.Message == "" {
				t.Errorf("bad error body: %+v, %v", e, err)
			}
			if e.Error.Code != tt.code {
				t.Errorf("code = %q, want %q", e.Error.Code, tt.code)
			}
		})
	}
}

func TestModelsAndHealth(t *testing.T) {
	srv := newTestServer(t)

	resp, err := http.Get(srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list api.ModelList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 2 || list.Data[0].ID != "demo" {
		t.Errorf("models = %+v", list.Data)
	}

	health, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Errorf("healthz = %d", health.StatusCode)
	}

	wrongMethod, err := http.Get(srv.URL + "/v1/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	wrongMethod.Body.Close()
	if wrongMethod.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET chat completions = %d, want 405", wrongMethod.StatusCode)
	}
}
