package embed

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SadisticGG/switchyard/internal/config"
)

func cosine(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func TestMock(t *testing.T) {
	m := NewMock(256)
	ctx := context.Background()
	v := func(s string) []float32 {
		out, err := m.Embed(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	a, again := v("What is the capital of France?"), v("What is the capital of France?")
	if cosine(a, again) < 0.9999 {
		t.Error("mock must be deterministic")
	}
	if n := math.Sqrt(cosine(a, a)); math.Abs(n-1) > 1e-5 {
		t.Errorf("norm = %v", n)
	}
	near := cosine(a, v("what's the capital of france"))
	far := cosine(a, v("Write a haiku about load balancers"))
	if near < 0.8 || far > 0.5 {
		t.Errorf("paraphrase %.3f, unrelated %.3f", near, far)
	}
}

func TestOpenAI(t *testing.T) {
	var got struct {
		Model string `json:"model"`
		Input string `json:"input"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer sk-test" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"data":[{"embedding":[3,4,0]}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "oa", Type: config.TypeOpenAI, BaseURL: srv.URL + "/v1", APIKey: "sk-test"}
	e, err := New(p, config.Embedding{Model: "text-embedding-3-small", Dimensions: 3})
	if err != nil {
		t.Fatal(err)
	}
	vec, err := e.Embed(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "text-embedding-3-small" || got.Input != "hello" {
		t.Errorf("request = %+v", got)
	}
	if math.Abs(float64(vec[0])-0.6) > 1e-6 || math.Abs(float64(vec[1])-0.8) > 1e-6 {
		t.Errorf("vector not normalized: %v", vec)
	}

	wrong, _ := New(p, config.Embedding{Model: "m", Dimensions: 1536})
	if _, err := wrong.Embed(context.Background(), "hello"); err == nil || !strings.Contains(err.Error(), "3 dimensions") {
		t.Errorf("dimension mismatch error = %v", err)
	}

	if _, err := New(config.Provider{Name: "a", Type: config.TypeAnthropic}, config.Embedding{}); err == nil {
		t.Error("anthropic has no embeddings API")
	}
}
