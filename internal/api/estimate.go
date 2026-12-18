package api

import "encoding/json"

// Token estimates stand in for usage the provider never reported, above all
// when a client hangs up before the usage chunk at the end of a stream.
// About four bytes per token is OpenAI's own rule of thumb.
const (
	bytesPerToken  = 4
	nonTextPart    = 1000 // an image or other non-text content part, in tokens
	tokensPerDelta = 1    // every content chunk carries at least one token
)

func tokensIn(bytes int) int { return (bytes + bytesPerToken - 1) / bytesPerToken }

// EstimatePromptTokens approximates the size of the request's input.
func (r *ChatRequest) EstimatePromptTokens() int {
	bytes, tokens := 0, 0
	for _, m := range r.Messages {
		var s string
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		switch {
		case json.Unmarshal(m.Content, &s) == nil:
			bytes += len(s)
		case json.Unmarshal(m.Content, &parts) == nil:
			for _, p := range parts {
				if p.Type == "text" {
					bytes += len(p.Text)
				} else {
					tokens += nonTextPart
				}
			}
		}
	}
	var extra struct {
		Tools json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(r.Raw, &extra) == nil {
		bytes += len(extra.Tools)
	}
	return tokens + tokensIn(bytes)
}

// OutputEstimator approximates completion tokens from what was generated.
type OutputEstimator struct{ chunks, bytes int }

// Add counts one streamed chunk or one whole completion body.
func (e *OutputEstimator) Add(payload []byte) {
	var p struct {
		Choices []struct {
			Delta   map[string]json.RawMessage `json:"delta"`
			Message map[string]json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return
	}
	for _, c := range p.Choices {
		n := generated(c.Delta) + generated(c.Message)
		if n > 0 {
			e.chunks += tokensPerDelta
			e.bytes += n
		}
	}
}

// generated sums everything but the role: content, reasoning, tool calls.
func generated(fields map[string]json.RawMessage) int {
	n := 0
	for name, raw := range fields {
		if name == "role" || string(raw) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			n += len(s)
		} else {
			n += len(raw)
		}
	}
	return n
}

// Tokens returns the estimate so far.
func (e *OutputEstimator) Tokens() int { return max(e.chunks, tokensIn(e.bytes)) }

// FillUsage returns reported usage raised to the estimate, for answers whose
// final usage is missing. Providers may report the prompt first and the
// completion only at the end, so each side is compared on its own.
func FillUsage(reported *Usage, prompt, completion int) *Usage {
	u := Usage{}
	if reported != nil {
		u = *reported
	}
	if u.PromptTokens == 0 {
		u.PromptTokens = prompt
	}
	u.CompletionTokens = max(u.CompletionTokens, completion)
	u.TotalTokens = u.PromptTokens + u.CompletionTokens
	return &u
}
