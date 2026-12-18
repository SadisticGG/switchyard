// Package cache serves repeated chat completions without calling a provider:
// an exact cache for identical requests and a semantic cache for requests
// whose last user message means the same thing as a cached one.
package cache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/SadisticGG/switchyard/internal/api"
)

// Fields that change how an answer is delivered, not what it says.
var deliveryFields = []string{"stream", "stream_options", "user"}

// Key identifies a request for cache lookups.
type Key struct {
	// Exact covers every field that influences the answer.
	Exact string
	// Context covers the same fields except the text of the last user message.
	// Empty when the request is not eligible for semantic caching.
	Context string
	// Prompt is that last user message, the text that gets embedded.
	Prompt string
}

// KeyFor fingerprints req within scope (an API key ID, or "global" when keys
// share the cache).
//
// The request is canonicalised by decoding it into maps and re-encoding it:
// encoding/json sorts map keys, so field order and whitespace don't matter.
// Numbers are kept as written (UseNumber), so 0.7 never turns into 0.69999.
func KeyFor(scope string, req *api.ChatRequest) (Key, error) {
	dec := json.NewDecoder(bytes.NewReader(req.Raw))
	dec.UseNumber()
	var fields map[string]any
	if err := dec.Decode(&fields); err != nil {
		return Key{}, fmt.Errorf("cache key: %w", err)
	}
	for _, f := range deliveryFields {
		delete(fields, f)
	}
	exact, err := digest(scope, "exact", fields)
	if err != nil {
		return Key{}, err
	}
	k := Key{Exact: exact}

	// Semantic matching only fuzzes the final user turn. Everything before it
	// (system prompt, history) and every parameter must match exactly: the same
	// question in a different conversation deserves a different answer.
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" {
		return k, nil
	}
	text, err := last.Text()
	if err != nil || strings.TrimSpace(text) == "" {
		return k, nil // images and other parts: exact matching only
	}
	msgs, ok := fields["messages"].([]any)
	if !ok || len(msgs) != len(req.Messages) {
		return k, nil
	}
	lastMsg, ok := msgs[len(msgs)-1].(map[string]any)
	if !ok {
		return k, nil
	}
	lastMsg = maps.Clone(lastMsg)
	delete(lastMsg, "content")

	ctxFields := maps.Clone(fields)
	ctxFields["messages"] = append(append([]any{}, msgs[:len(msgs)-1]...), lastMsg)
	if k.Context, err = digest(scope, "context", ctxFields); err != nil {
		return Key{}, err
	}
	k.Prompt = text
	return k, nil
}

func digest(scope, kind string, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("cache key: %w", err)
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v1\x00%s\x00%s\x00", kind, scope)
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil)), nil
}
