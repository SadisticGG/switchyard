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

## M2 — Keys, usage and money ✅ (current)
- Virtual API keys (hashed, stored in PostgreSQL), per-key allowed models
- Token usage and cost accounting per request, streams included (price table in config)
- Budgets per key (monthly USD cap) and rate limits (Redis fixed window)
- Admin API for keys and usage reports
- Embedded migrations, integration tests with testcontainers, docker compose stack

## M3 — Observability
- Prometheus metrics: requests, latency, time-to-first-token, tokens, cost, fallbacks
- OpenTelemetry traces (gateway → provider spans)
- Grafana dashboard + `docker compose` stack (gateway, Postgres, Redis, Prometheus, Grafana)

## M4 — Caching
- Exact-match response cache (Redis)
- Semantic cache (embeddings + pgvector) with similarity threshold

## M5 — Resilience and smart routing
- Circuit breaker per provider, active health checks
- Retries with jittered backoff, per-target timeouts
- Weighted and latency-based load balancing

## M6 — Admin UI (Next.js)
- Keys management, spend dashboards, request log explorer

## M7 — Proof
- k6 load tests, benchmark numbers in README (RPS, p99 overhead)
- Helm chart, public demo deployment

## Stretch
- Tool/function calling translation for Anthropic
- MCP server exposing usage and cost data to AI agents
