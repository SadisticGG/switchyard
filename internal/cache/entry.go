package cache

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
)

// Entry is a cached completion.
type Entry struct {
	// Body is the OpenAI-format chat.completion as the client received it.
	Body     json.RawMessage `json:"body"`
	Provider string          `json:"provider"`
	Model    string          `json:"model"` // upstream model
	Usage    *api.Usage      `json:"usage,omitempty"`
	// CostMicros is what the original request cost: the saving on every hit.
	CostMicros int64     `json:"cost_micros"`
	CreatedAt  time.Time `json:"created_at"`
}

// completion parses Body when it can be replayed as a stream: plain text
// choices only. Tool calls, audio and the like are served to non-streaming
// requests but not replayed, because ChatChunk does not model them.
func (e *Entry) completion() (*api.ChatResponse, bool) {
	var raw struct {
		Choices []struct {
			Message map[string]json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(e.Body, &raw); err != nil || len(raw.Choices) == 0 {
		return nil, false
	}
	for _, c := range raw.Choices {
		for field, v := range c.Message {
			if field != "role" && field != "content" && !isEmpty(v) {
				return nil, false
			}
		}
	}
	var resp api.ChatResponse
	if err := json.Unmarshal(e.Body, &resp); err != nil {
		return nil, false
	}
	return &resp, true
}

// Replayable reports whether the entry can answer a streaming request.
func (e *Entry) Replayable() bool {
	_, ok := e.completion()
	return ok
}

// Chunks renders the entry as the SSE data payloads of a stream: a role chunk,
// the content, a finish chunk and, if asked for, a usage chunk.
func (e *Entry) Chunks(includeUsage bool) ([][]byte, bool) {
	resp, ok := e.completion()
	if !ok {
		return nil, false
	}
	chunk := func(choices []api.ChunkChoice, u *api.Usage) []byte {
		b, _ := json.Marshal(api.ChatChunk{
			ID: resp.ID, Object: "chat.completion.chunk", Created: resp.Created, Model: resp.Model,
			Choices: choices, Usage: u,
		})
		return b
	}
	var out [][]byte
	for _, c := range resp.Choices {
		out = append(out,
			chunk([]api.ChunkChoice{{Index: c.Index, Delta: api.Delta{Role: "assistant"}}}, nil),
			chunk([]api.ChunkChoice{{Index: c.Index, Delta: api.Delta{Content: c.Message.Content}}}, nil),
		)
	}
	for _, c := range resp.Choices {
		finish := c.FinishReason
		out = append(out, chunk([]api.ChunkChoice{{Index: c.Index, FinishReason: &finish}}, nil))
	}
	if includeUsage && resp.Usage != nil {
		out = append(out, chunk([]api.ChunkChoice{}, resp.Usage))
	}
	return out, true
}

func isEmpty(v json.RawMessage) bool {
	s := strings.TrimSpace(string(v))
	return s == "" || s == "null" || s == "[]" || s == `""`
}

// maxAssembled caps how much streamed text is buffered for caching.
const maxAssembled = 1 << 20

// Assembler rebuilds a chat.completion from the chunks of a stream, so that
// streamed answers are cached too. It gives up (Result returns false) on
// anything it cannot represent faithfully: tool calls, unknown delta fields,
// unfinished choices, oversized answers.
type Assembler struct {
	id, model string
	created   int64
	choices   map[int]*assembled
	size      int
	broken    bool
}

type assembled struct {
	content strings.Builder
	finish  string
}

// NewAssembler returns an empty Assembler.
func NewAssembler() *Assembler { return &Assembler{choices: map[int]*assembled{}} }

// Add consumes one SSE data payload.
func (a *Assembler) Add(data []byte) {
	if a.broken {
		return
	}
	var c struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
		Model   string `json:"model"`
		Choices []struct {
			Index        int                        `json:"index"`
			Delta        map[string]json.RawMessage `json:"delta"`
			FinishReason *string                    `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		a.broken = true
		return
	}
	if a.id == "" {
		a.id, a.created, a.model = c.ID, c.Created, c.Model
	}
	for _, ch := range c.Choices {
		st := a.choices[ch.Index]
		if st == nil {
			st = &assembled{}
			a.choices[ch.Index] = st
		}
		for field, v := range ch.Delta {
			switch field {
			case "role":
			case "content":
				var text *string
				if err := json.Unmarshal(v, &text); err != nil {
					a.broken = true
					return
				}
				if text != nil {
					st.content.WriteString(*text)
					a.size += len(*text)
				}
			default:
				if !isEmpty(v) { // tool_calls, function_call, audio, reasoning...
					a.broken = true
					return
				}
			}
		}
		if ch.FinishReason != nil {
			st.finish = *ch.FinishReason
		}
	}
	if a.size > maxAssembled {
		a.broken = true
	}
}

// Result returns the assembled chat.completion body, or false if the stream
// cannot be cached.
func (a *Assembler) Result(u *api.Usage) ([]byte, bool) {
	if a.broken || len(a.choices) == 0 {
		return nil, false
	}
	idx := make([]int, 0, len(a.choices))
	for i := range a.choices {
		idx = append(idx, i)
	}
	sort.Ints(idx)

	resp := api.ChatResponse{ID: a.id, Object: "chat.completion", Created: a.created, Model: a.model, Usage: u}
	for _, i := range idx {
		st := a.choices[i]
		if st.finish == "" {
			return nil, false // the stream ended early
		}
		resp.Choices = append(resp.Choices, api.Choice{
			Index:        i,
			Message:      api.ResponseMessage{Role: "assistant", Content: st.content.String()},
			FinishReason: st.finish,
		})
	}
	b, err := json.Marshal(resp)
	return b, err == nil
}
