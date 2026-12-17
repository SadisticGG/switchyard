# Roadmap

Each milestone ends with green CI, updated docs and something you can demo.

## M1 — Core proxy ✅ (v0.1.0)
- OpenAI-compatible `POST /v1/chat/completions` and `GET /v1/models`
- Providers: OpenAI-compatible (OpenAI, Gemini, Ollama, vLLM, OpenRouter...), Anthropic, mock
- Streaming (SSE) with on-the-fly Anthropic → OpenAI translation
- Model aliases with ordered fallback on retryable errors (429, 5xx, network)
- Direct addressing: `provider/model`
- Structured logs (slog), request IDs, panic recovery, graceful shutdown
- Unit + end-to-end tests, Dockerfile, GitHub Actions CI

## M2 — Keys, usage and money ✅
- Virtual API keys (hashed, stored in PostgreSQL), per-key allowed models
- Token usage and cost accounting per request, streams included (price table in config)
- Budgets per key (monthly USD cap) and rate limits (Redis fixed window)
- Admin API for keys and usage reports
- Embedded migrations, integration tests with testcontainers, docker compose stack

## M3 — Observability ✅
- Prometheus metrics: requests, latency, time to first token, provider outcomes, fallbacks, tokens, cost, rejections
- OpenTelemetry traces: server span, one client span per provider attempt with GenAI semantic-convention attributes,
  outgoing HTTP spans with W3C trace context; trace IDs in access logs
- `/readyz` with PostgreSQL and Redis checks
- Grafana dashboard provisioned in the `docker compose` stack (Prometheus, Grafana, Jaeger)
- Chaos options for the mock provider (random latency and failures) and a load generator

## M4 — Caching ✅
- Exact-match response cache (Redis or memory), canonical request fingerprints
- Semantic cache: embeddings (OpenAI-compatible or offline mock) + pgvector HNSW with filtered
  iterative scans; only the last user message is matched fuzzily
- Streamed answers reassembled and cached, cached answers replayed as streams
- Per-key isolation, `Cache-Control: no-cache / no-store`, savings in usage reports and metrics
- Grafana cache row: hit rate, money saved, lookups, similarity distribution, embedding latency

## M5 — Resilience and smart routing ✅
- Circuit breaker per provider model (consecutive failures, single half-open probe, growing pause)
- Background health checks with panic mode
- Retries with full-jitter backoff on the same target, per-target timeouts
- Strategies: fallback, weighted, latency (EWMA with re-measurement)
- 503 + `Retry-After` when every provider is short-circuited; `GET /admin/routing`
- Grafana "Resilience" row; race detector and golangci-lint clean

## M6 — Admin console ✅
- Report API: summary, time series, breakdowns by key / model / provider, paged request log;
  one contract test run against the in-memory and PostgreSQL implementations
- Next.js console (App Router, Cache Components): overview dashboards, key management with budgets,
  request log with filters, live routing state
- Server-side gateway calls only; the admin token lives in an encrypted `httpOnly` session cookie
- Container image (standalone output), `docker compose` service, CI job (lint, types, tests, build)

## M7 — Proof ✅ (current)
- Benchmark stand: fake upstream with a fixed delay, the gateway as bare proxy and with every
  feature on, k6 scenarios for overhead, streaming and throughput; numbers in `bench/README.md`
- Profiling-driven fix: Redis commands batched into shared pipelines (full stack 3,000 → 4,000 rps per 2 CPUs)
- Optional pprof listener (`server.debug_addr`)
- Helm chart: gateway and console, restricted security context, graceful rollouts, HPA, PDB,
  ServiceMonitor, Ingress; linted and schema-validated in CI
- Release workflow: multi-arch images and the chart published to GHCR on a version tag
- Next: a public demo deployment

## Stretch
- Tool/function calling translation for Anthropic
- MCP server exposing usage and cost data to AI agents
