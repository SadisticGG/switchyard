// Package embed turns text into vectors for the semantic cache.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/SadisticGG/switchyard/internal/config"
)

// Embedder returns unit-length vectors of a fixed dimension.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
	Dimensions() int
}

// New builds the embedder for the configured provider.
func New(p config.Provider, e config.Embedding) (Embedder, error) {
	switch p.Type {
	case config.TypeOpenAI:
		return &OpenAI{
			baseURL: p.BaseURL, apiKey: p.APIKey, model: e.Model, dims: e.Dimensions,
			client: &http.Client{Timeout: 10 * time.Second, Transport: otelhttp.NewTransport(http.DefaultTransport)},
		}, nil
	case config.TypeMock:
		return NewMock(e.Dimensions), nil
	default:
		return nil, fmt.Errorf("embeddings: provider %q of type %q has no embeddings API", p.Name, p.Type)
	}
}

// OpenAI calls an OpenAI-compatible POST /embeddings endpoint
// (OpenAI, Azure-style proxies, Ollama, vLLM, Gemini's compatibility API...).
type OpenAI struct {
	baseURL, apiKey, model string
	dims                   int
	client                 *http.Client
}

// Dimensions implements Embedder.
func (o *OpenAI) Dimensions() int { return o.dims }

// Embed implements Embedder.
func (o *OpenAI) Embed(ctx context.Context, text string) ([]float32, error) {
	body, _ := json.Marshal(map[string]any{"model": o.model, "input": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.apiKey)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embeddings: status %d: %s", resp.StatusCode, bytes.TrimSpace(raw[:min(len(raw), 300)]))
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	if len(out.Data) == 0 {
		return nil, errors.New("embeddings: empty response")
	}
	vec := out.Data[0].Embedding
	if len(vec) != o.dims {
		return nil, fmt.Errorf("embeddings: model %s returned %d dimensions, config says %d", o.model, len(vec), o.dims)
	}
	return Normalize(vec), nil
}

// Mock embeds text by feature hashing words and character trigrams.
// It has no idea what words mean, but rephrasings that share most words
// ("What is the capital of France?" / "what's the capital of france")
// land close together, which is enough to demo and test the semantic cache
// offline and deterministically.
type Mock struct{ dims int }

// NewMock returns a Mock producing vectors of the given dimension.
func NewMock(dims int) *Mock { return &Mock{dims: dims} }

// Dimensions implements Embedder.
func (m *Mock) Dimensions() int { return m.dims }

// Embed implements Embedder.
func (m *Mock) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	vec := make([]float32, m.dims)
	add := func(feature string, weight float32) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feature))
		sum := h.Sum64()
		sign := float32(1)
		if sum>>63 == 1 { // a sign bit keeps collisions from only ever adding up
			sign = -1
		}
		vec[sum%uint64(m.dims)] += sign * weight
	}
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, w := range words {
		add("w:"+w, 1)
		padded := []rune(" " + w + " ")
		for i := 0; i+3 <= len(padded); i++ {
			add("t:"+string(padded[i:i+3]), 0.5)
		}
	}
	return Normalize(vec), nil
}

// Normalize scales v to unit length in place and returns it.
func Normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
	return v
}
