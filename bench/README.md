# Benchmarks

How much latency Switchyard adds to an LLM call, and how much traffic one instance carries.

## Setup

```
k6 ──▶ upstream            fake OpenAI-compatible API, answers after exactly 50 ms
k6 ──▶ gw-proxy ──▶ upstream   gateway as a bare proxy
k6 ──▶ gw-full  ──▶ upstream   gateway with everything on (below)
                 ├─ PostgreSQL  key lookup (cached), usage events (batched COPY)
                 └─ Redis       rate limit, budget counter, exact cache lookup and store
```

- **The upstream is fake on purpose.** A real model's latency (hundreds of milliseconds to
  seconds, and noisy) would bury a sub-millisecond overhead. A fixed 50 ms delay makes the
  difference between "direct" and "through the gateway" the gateway's own cost.
- **`gw-full` runs every per-request feature.** It authenticates an API key and checks its
  rate limit, looks the request up in the exact cache and stores the answer, counts tokens and
  cost, increments the key's spend counter, records a usage event and updates the Prometheus
  metrics. Each prompt is unique, so every request misses the cache and goes upstream, which is
  the expensive path.
- **What is excluded.** Access logs are off (`log_level: warn`) and tracing is off.
- **Resources.** Each gateway is limited to **2 CPUs**. The host was an AMD Ryzen 5 7500F
  (6 cores, 12 threads) with 32 GB RAM, running Docker Desktop on Windows 11 (WSL 2), with
  k6 2.4.0.
- **Method.** Each measurement follows a warm-up whose samples are discarded. Arrival rates are
  open (constant-arrival-rate), so a slow target cannot slow the load down and hide its own
  latency.

## Results

### Latency added (non-streaming, 60 s per target)

| Rate | Target | p50 | p90 | p99 | Added at p50 | Added at p99 |
|---|---|---|---|---|---|---|
| 500 rps | direct | 50.51 ms | 51.23 ms | 51.35 ms | | |
| | proxy | 50.89 ms | 51.50 ms | 51.67 ms | **+0.38 ms** | **+0.32 ms** |
| | full | 51.48 ms | 52.01 ms | 52.27 ms | **+0.97 ms** | **+0.92 ms** |
| 2,000 rps | direct | 50.48 ms | 50.98 ms | 51.33 ms | | |
| | proxy | 51.00 ms | 51.46 ms | 51.74 ms | **+0.52 ms** | **+0.41 ms** |
| | full | 51.30 ms | 51.96 ms | 65.70 ms | **+0.82 ms** | +14.4 ms |

At 2,000 rps the full stack uses about half of its two CPUs, and the p99 shows queueing for them.

### Streaming (200 rps, a 9-word answer streamed 5 ms per word)

| Target | Time to first byte p50 | p99 | Whole stream p50 |
|---|---|---|---|
| direct | 50.90 ms | 51.32 ms | 97.37 ms |
| proxy | 50.96 ms | 51.90 ms | 96.02 ms |
| full | 51.37 ms | 52.42 ms | 95.32 ms |

The first chunk reaches the client **0.5 ms** after it would have arrived without the gateway.
Chunks are flushed as they arrive, nothing is buffered. Whole-stream times vary by about 2 ms
between runs, because the 5 ms timers between chunks jitter more than the gateway's overhead.

### Throughput (2 CPUs per gateway, 40 s per step)

| Offered | direct p99 | proxy p99 | full p99 | full served |
|---|---|---|---|---|
| 1,000 rps | 51.3 ms | 51.7 ms | 52.7 ms | 1,000 rps |
| 2,000 rps | 51.4 ms | 52.2 ms | 58.1 ms | 2,000 rps |
| 3,000 rps | 51.3 ms | 73.9 ms | 71.3 ms | 3,000 rps |
| 4,000 rps | 51.4 ms | 55.4 ms | 75.7 ms | 4,000 rps |
| 5,000 rps | 51.4 ms | 65.9 ms | 2,454 ms | 4,429 rps |
| 6,000 rps | 51.4 ms | 74.7 ms | overloaded | 719 rps |

- **The bare proxy** keeps up with 6,000 rps on two CPUs. Its p99 stays within 25 ms of the
  upstream's, and the load generator was the limit, not the proxy.
- **The full stack** carries **4,000 rps per two CPUs** with a p99 under 76 ms. It saturates
  between 4,000 and 5,000 rps. Past that point it accepts more than it can serve and latency
  climbs without bound. Scale out instead: the Helm chart's HPA adds replicas on CPU.
- **Why 4,000 and not 3,000.** The first run of this benchmark saturated at about 3,000 rps.
  A CPU profile showed four Redis round trips per request taking a third of the CPU, which led
  to [batching them into shared pipelines](../docs/ARCHITECTURE.md#performance-m7).

Raw k6 output of every run lands in `bench/results/`, which is not committed.

## Running it

```bash
docker compose -f bench/docker-compose.yml up -d --build --wait

bench/run.sh overhead                      # RATE=500 by default
RATE=2000 bench/run.sh overhead
bench/run.sh stream
RATES="1000 2000 4000" bench/run.sh throughput full   # or direct, proxy

UPSTREAM_DELAY=200ms docker compose -f bench/docker-compose.yml up -d upstream  # another upstream delay
docker compose -f bench/docker-compose.yml down
```

The gateways in the bench serve the Go profiler on port 6060 inside the bench network
(`server.debug_addr`), for example:

```bash
docker run --rm --network switchyard-bench_default -v "$PWD:/out" curlimages/curl \
  -so /out/cpu.pprof "http://gw-full:6060/debug/pprof/profile?seconds=15"
go tool pprof -top cpu.pprof
```
