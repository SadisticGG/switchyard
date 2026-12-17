// Command upstream is a minimal OpenAI-compatible server for benchmarks: it
// answers every chat completion with the same text after a fixed delay, so
// that the latency added by the gateway in front of it can be measured.
//
//	go run ./bench/upstream -addr :9000 -delay 50ms
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

const answer = "Switchyard routes this request to the best available provider."

type request struct {
	Model         string `json:"model"`
	Stream        bool   `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Messages []struct {
		Content string `json:"content"`
	} `json:"messages"`
}

func main() {
	addr := flag.String("addr", ":9000", "listen address")
	delay := flag.Duration("delay", 50*time.Millisecond, "time before a completion, or before a stream's first chunk")
	chunkGap := flag.Duration("chunk-gap", 5*time.Millisecond, "time between stream chunks")
	flag.Parse()

	words := strings.Fields(answer)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"bench-model","object":"model","owned_by":"bench"}]}`))
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":{"message":"bad json","type":"invalid_request_error"}}`, http.StatusBadRequest)
			return
		}
		prompt := 0
		for _, m := range req.Messages {
			prompt += len(strings.Fields(m.Content))
		}
		usage := fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, prompt, len(words), prompt+len(words))
		id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
		created := time.Now().Unix()

		select {
		case <-time.After(*delay):
		case <-r.Context().Done():
			return
		}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q,"object":"chat.completion","created":%d,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":%s}`,
				id, created, req.Model, answer, usage)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, _ := w.(http.Flusher)
		var buf bytes.Buffer
		send := func(delta, finish string) {
			buf.Reset()
			fin := "null"
			if finish != "" {
				fin = `"` + finish + `"`
			}
			fmt.Fprintf(&buf, "data: {\"id\":%q,\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%s}]}\n\n",
				id, created, req.Model, delta, fin)
			_, _ = w.Write(buf.Bytes())
			if flusher != nil {
				flusher.Flush()
			}
		}
		send(`{"role":"assistant","content":""}`, "")
		for i, word := range words {
			if i > 0 {
				select {
				case <-time.After(*chunkGap):
				case <-r.Context().Done():
					return
				}
				word = " " + word
			}
			b, _ := json.Marshal(word)
			send(`{"content":`+string(b)+`}`, "")
		}
		send(`{}`, "stop")
		if req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
			_, _ = fmt.Fprintf(w, "data: {\"id\":%q,\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[],\"usage\":%s}\n\n", id, created, req.Model, usage)
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	})

	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("bench upstream on %s, delay %s", *addr, *delay)
	log.Fatal(srv.ListenAndServe())
}
