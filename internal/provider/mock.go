package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/SadisticGG/switchyard/internal/api"
)

// Mock is an offline provider that echoes the last user message.
// It is used for demos, tests and load testing the gateway itself.
type Mock struct {
	name       string
	latency    time.Duration
	jitter     time.Duration
	failStatus int
	failRate   float64

	outageEvery, outageFor time.Duration
	start                  time.Time
	now                    func() time.Time
}

// WithOutage makes the provider fail everything with 503 for the first
// duration of every period, counting from creation: a provider that goes
// down and comes back, to watch breakers and health checks work. It returns p.
func (p *Mock) WithOutage(every, duration time.Duration) *Mock {
	p.outageEvery, p.outageFor = every, duration
	return p
}

func (p *Mock) inOutage() bool {
	if p.outageEvery <= 0 || p.outageFor <= 0 {
		return false
	}
	return p.now().Sub(p.start)%p.outageEvery < p.outageFor
}

// Ping implements Pinger: it fails during a simulated outage or when every
// request is set to fail.
func (p *Mock) Ping(context.Context) error {
	if p.inOutage() || p.failStatus >= 500 {
		return &Error{Provider: p.name, StatusCode: http.StatusServiceUnavailable, Message: "simulated outage"}
	}
	return nil
}

// WithChaos adds a random extra delay in [0, jitter) to every wait and makes
// a share failRate (0..1) of requests fail with 503. It returns p.
func (p *Mock) WithChaos(jitter time.Duration, failRate float64) *Mock {
	p.jitter, p.failRate = jitter, failRate
	return p
}

func (p *Mock) delay() time.Duration {
	if p.jitter <= 0 {
		return p.latency
	}
	return p.latency + rand.N(p.jitter)
}

// NewMock returns a mock provider. If failStatus is non-zero every request
// fails with that status, which is handy for demonstrating fallback.
func NewMock(name string, latency time.Duration, failStatus int) *Mock {
	return &Mock{name: name, latency: latency, failStatus: failStatus, start: time.Now(), now: time.Now}
}

// Name implements Provider.
func (p *Mock) Name() string { return p.name }

// Complete implements Provider.
func (p *Mock) Complete(ctx context.Context, req *api.ChatRequest, model string) (*Response, error) {
	if err := p.fail(); err != nil {
		return nil, err
	}
	if err := sleep(ctx, p.delay()); err != nil {
		return nil, &Error{Provider: p.name, Err: err}
	}
	reply := p.reply(req)
	usage := mockUsage(req, reply)
	body, err := json.Marshal(api.ChatResponse{
		ID:      "mock-" + model,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []api.Choice{{
			Message:      api.ResponseMessage{Role: "assistant", Content: reply},
			FinishReason: "stop",
		}},
		Usage: usage,
	})
	if err != nil {
		return nil, err
	}
	return &Response{Body: body, Usage: usage}, nil
}

// mockUsage counts words as tokens: good enough to exercise billing.
func mockUsage(req *api.ChatRequest, reply string) *api.Usage {
	prompt, completion := countWords(req), len(strings.Fields(reply))
	return &api.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}
}

// Stream implements Provider.
func (p *Mock) Stream(ctx context.Context, req *api.ChatRequest, model string) (Stream, error) {
	if err := p.fail(); err != nil {
		return nil, err
	}
	created := time.Now().Unix()
	reply := p.reply(req)
	usage := mockUsage(req, reply)
	chunk := func(d api.Delta, finish *string, u *api.Usage) []byte {
		b, _ := json.Marshal(api.ChatChunk{
			ID: "mock-" + model, Object: "chat.completion.chunk", Created: created, Model: model,
			Choices: []api.ChunkChoice{{Delta: d, FinishReason: finish}},
			Usage:   u,
		})
		return b
	}

	chunks := [][]byte{chunk(api.Delta{Role: "assistant"}, nil, nil)}
	for _, word := range strings.SplitAfter(reply, " ") {
		chunks = append(chunks, chunk(api.Delta{Content: word}, nil, nil))
	}
	stop := "stop"
	var final *api.Usage
	if req.WantsUsage() {
		final = usage
	}
	chunks = append(chunks, chunk(api.Delta{}, &stop, final))

	return &mockStream{ctx: ctx, provider: p.name, delay: p.delay, chunks: chunks, usage: usage}, nil
}

func (p *Mock) fail() error {
	switch {
	case p.failStatus != 0:
		return &Error{Provider: p.name, StatusCode: p.failStatus, Message: "simulated failure"}
	case p.inOutage():
		return &Error{Provider: p.name, StatusCode: http.StatusServiceUnavailable, Message: "simulated outage"}
	case p.failRate > 0 && rand.Float64() < p.failRate:
		return &Error{Provider: p.name, StatusCode: http.StatusServiceUnavailable, Message: "simulated random failure"}
	}
	return nil
}

func (p *Mock) reply(req *api.ChatRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			text, _ := req.Messages[i].Text()
			return fmt.Sprintf("[%s] You said: %s", p.name, text)
		}
	}
	return fmt.Sprintf("[%s] Hello from the mock provider.", p.name)
}

func countWords(req *api.ChatRequest) int {
	n := 0
	for _, m := range req.Messages {
		text, _ := m.Text()
		n += len(strings.Fields(text))
	}
	return n
}

type mockStream struct {
	ctx      context.Context
	provider string
	delay    func() time.Duration
	chunks   [][]byte
	usage    *api.Usage
}

func (s *mockStream) Usage() *api.Usage { return s.usage }

func (s *mockStream) Recv() ([]byte, error) {
	if len(s.chunks) == 0 {
		return nil, io.EOF
	}
	if err := sleep(s.ctx, s.delay()); err != nil {
		return nil, &Error{Provider: s.provider, Err: err}
	}
	c := s.chunks[0]
	s.chunks = s.chunks[1:]
	return c, nil
}

func (s *mockStream) Close() error { return nil }

// sleep waits for d or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
