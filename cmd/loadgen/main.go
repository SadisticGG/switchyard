// Command loadgen sends a steady mix of chat requests to a Switchyard
// gateway, to fill dashboards in demos and to smoke-test under load.
//
//	go run ./cmd/loadgen -key sy-... -duration 2m -concurrency 8
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

var prompts = []string{
	"Summarize the plot of a heist movie in two sentences",
	"Explain what an LLM gateway does",
	"Write a haiku about load balancers",
	"List three ways to reduce cloud costs",
	"Translate good morning to Spanish",
	"Why do circuit breakers matter in distributed systems",
}

// prompt returns a request text: mostly the fixed prompts, which the exact
// cache answers after the first time; some rephrased, which only the semantic
// cache can answer; some with a random suffix, which the exact cache never
// matches and the semantic cache does or not depending on the threshold.
func prompt() string {
	p := prompts[rand.IntN(len(prompts))]
	switch r := rand.Float64(); {
	case r < 0.5:
		return p
	case r < 0.65:
		return "Please " + strings.ToLower(p[:1]) + p[1:]
	case r < 0.8:
		return strings.ToLower(p) + "?"
	default:
		return fmt.Sprintf("%s, case #%d", p, rand.IntN(1_000_000))
	}
}

type result struct {
	status  int
	latency time.Duration
}

func main() {
	var (
		url         = flag.String("url", "http://localhost:8080", "gateway base URL")
		key         = flag.String("key", os.Getenv("SWITCHYARD_KEY"), "gateway API key (or $SWITCHYARD_KEY)")
		models      = flag.String("models", "demo,fast", "comma-separated models to pick from")
		concurrency = flag.Int("concurrency", 8, "parallel workers")
		duration    = flag.Duration("duration", time.Minute, "how long to run")
		streamRatio = flag.Float64("stream", 0.5, "share of streaming requests, 0..1")
		pause       = flag.Duration("pause", 100*time.Millisecond, "pause between a worker's requests")
	)
	flag.Parse()
	modelList := strings.Split(*models, ",")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()

	results := make(chan result, 1024)
	var wg sync.WaitGroup
	for range *concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				model := modelList[rand.IntN(len(modelList))]
				stream := rand.Float64() < *streamRatio
				if r, ok := send(ctx, *url, *key, model, stream); ok {
					results <- r
				}
				select {
				case <-ctx.Done():
				case <-time.After(*pause):
				}
			}
		}()
	}
	go func() { wg.Wait(); close(results) }()

	fmt.Printf("sending to %s with %d workers for %s (Ctrl+C to stop)\n", *url, *concurrency, *duration)
	statuses := map[int]int{}
	var latencies []time.Duration
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case r, ok := <-results:
			if !ok {
				report(statuses, latencies)
				return
			}
			statuses[r.status]++
			latencies = append(latencies, r.latency)
		case <-tick.C:
			fmt.Printf("  %d requests so far\n", len(latencies))
		}
	}
}

// send runs one request and reports its status and full latency.
// Requests cut short by the end of the run are not reported.
func send(ctx context.Context, base, key, model string, stream bool) (result, bool) {
	body, _ := json.Marshal(map[string]any{
		"model":    model,
		"stream":   stream,
		"messages": []map[string]string{{"role": "user", "content": prompt()}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return result{}, false
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return result{}, false
		}
		return result{status: 0, latency: time.Since(start)}, true
	}
	defer func() { _ = resp.Body.Close() }()
	if stream && resp.StatusCode == http.StatusOK {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() { // read until [DONE] so the latency covers the whole answer
		}
	} else {
		_, _ = io.Copy(io.Discard, resp.Body)
	}
	if ctx.Err() != nil {
		return result{}, false
	}
	return result{status: resp.StatusCode, latency: time.Since(start)}, true
}

func report(statuses map[int]int, latencies []time.Duration) {
	if len(latencies) == 0 {
		fmt.Println("no requests completed")
		return
	}
	slices.Sort(latencies)
	pct := func(p float64) time.Duration { return latencies[int(p*float64(len(latencies)-1))] }

	codes := make([]int, 0, len(statuses))
	for c := range statuses {
		codes = append(codes, c)
	}
	sort.Ints(codes)

	fmt.Printf("\n%d requests\n", len(latencies))
	for _, c := range codes {
		label := fmt.Sprint(c)
		if c == 0 {
			label = "network error"
		}
		fmt.Printf("  %-14s %d\n", label, statuses[c])
	}
	fmt.Printf("latency p50 %s  p95 %s  p99 %s\n",
		pct(0.50).Round(time.Millisecond), pct(0.95).Round(time.Millisecond), pct(0.99).Round(time.Millisecond))
}
