# Switchyard

**A fast, OpenAI-compatible LLM gateway written in Go.**
Point any OpenAI SDK at Switchyard and route requests across OpenAI, Anthropic, Gemini,
Ollama and other providers with automatic fallback, streaming and one consistent API.

[![CI](https://github.com/SadisticGG/switchyard/actions/workflows/ci.yml/badge.svg)](https://github.com/SadisticGG/switchyard/actions/workflows/ci.yml)

```
your app ──(OpenAI API)──▶ Switchyard ──▶ Anthropic  ✗ 529 overloaded
                                     └──▶ OpenAI     ✓ served
```

## Why

Production LLM apps hit the same problems: providers go down or rate-limit, every vendor has a
different API, and switching models means changing code. Switchyard moves those concerns out of
your application and into one small, observable service.

## Features

- **OpenAI-compatible API**: `POST /v1/chat/completions`, `GET /v1/models`, works with existing SDKs
- **Multiple providers**: OpenAI-compatible (OpenAI, Gemini, Ollama, vLLM, OpenRouter), Anthropic, mock
- **Model aliases with fallback**: `smart → [claude, gpt]`; moves to the next target on 429, 5xx, timeouts and network errors
- **Resilience**: circuit breaker per provider model, background health checks, retries with jittered
  backoff, per-target timeouts; when every provider is down the gateway answers 503 with `Retry-After`
  at once instead of making clients wait
- **Routing strategies**: ordered fallback, weighted traffic split, or lowest recent latency
- **Streaming**: SSE pass-through, plus live Anthropic → OpenAI stream translation
- **Direct addressing**: `"model": "anthropic/claude-sonnet-5-5"`
- **Production basics**: structured JSON logs, request IDs, panic recovery, graceful shutdown, distroless image
- **Lossless pass-through**: fields the gateway doesn't model (tools, `response_format`) still reach OpenAI-compatible upstreams
- **Virtual API keys**: issue `sy-...` keys per team or app; only SHA-256 hashes are stored
- **Cost tracking**: token usage and USD cost per request, including streams, from a price table
- **Budgets and rate limits**: monthly USD caps and requests-per-minute per key, shared across instances via Redis
- **Per-key model allowlists** and an **admin API** for keys and usage reports
- **Admin console** (Next.js): spend and latency dashboards, key management with budgets,
  a filterable request log, live provider health and circuit breakers
- **Observability**: Prometheus metrics (latency, time to first token, fallbacks, tokens, spend),
  OpenTelemetry traces with GenAI attributes, trace IDs in logs, a ready-made Grafana dashboard
- **Health probes**: `/healthz` (liveness) and `/readyz` (PostgreSQL and Redis reachable)
- **Response cache**: exact matches in Redis, semantic matches (same question, different words)
  in PostgreSQL with pgvector; streams are cached and replayed; hits are free and the saving is reported

## Performance

Measured with k6 against a fake upstream that answers in exactly 50 ms, with the gateway
limited to 2 CPUs ([method and full results](bench/README.md)):

| | Added latency p50 | Added latency p99 | Sustained per 2 CPUs |
|---|---|---|---|
| Bare proxy | +0.4 ms | +0.3 ms | 6,000+ rps (load generator was the limit) |
| Full stack: keys, rate limits, budgets, cache, usage, metrics | +1.0 ms | +0.9 ms | 4,000 rps, p99 76 ms |

Streams reach the client 0.5 ms after the upstream sends the first chunk.

See [docs/ROADMAP.md](docs/ROADMAP.md) for what comes next.

## Quick start (no API keys needed)

```bash
go run ./cmd/switchyard -config configs/demo.yaml
```

The demo config has a provider that always fails and a healthy one, so you can watch fallback happen:

```bash
curl -si localhost:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"demo","messages":[{"role":"user","content":"Hello!"}]}'
```

```
HTTP/1.1 200 OK
X-Switchyard-Provider: steady
X-Switchyard-Model: mock-small
...
{"id":"mock-mock-small","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"[steady] You said: Hello!"}, ...}]}
```

After five failures `flaky`'s circuit breaker opens and requests go straight to `steady`, without
the failed hop. The `resilient` alias points at `blinky`, which is down for the first 20 seconds of
every minute: its health check takes it out of rotation within seconds and puts it back afterwards
(watch the logs).

Streaming:

```bash
curl -N localhost:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"demo","stream":true,"messages":[{"role":"user","content":"Stream this"}]}'
```

## Full stack: keys, budgets, PostgreSQL, Redis

```bash
docker compose up --build
```

Create a key with a $5 monthly budget and a 60 requests/minute limit
(`dev-admin-token-local` is set in `docker-compose.yml` for local use only):

```bash
curl -s localhost:8080/admin/keys \
  -H 'Authorization: Bearer dev-admin-token-local' \
  -d '{"name":"my-app","monthly_budget_usd":5,"rpm_limit":60,"allowed_models":["demo","fast"]}'
```

```json
{"id":"key_9f2c...","name":"my-app","prefix":"sy-Qm3x7a","secret":"sy-Qm3x7a...","monthly_budget_usd":5,"rpm_limit":60, ...}
```

The `secret` is shown once. Use it as the API key:

```bash
curl -s localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sy-Qm3x7a..." \
  -d '{"model":"demo","messages":[{"role":"user","content":"Hello!"}]}'

curl -s localhost:8080/admin/keys/key_9f2c.../usage -H 'Authorization: Bearer dev-admin-token-local'
# {"requests":1,"prompt_tokens":1,"completion_tokens":4,"cost_usd":0.009,"monthly_budget_usd":5, ...}
```

| Admin endpoint | |
|---|---|
| `POST /admin/keys` | Create a key: `name`, optional `allowed_models`, `monthly_budget_usd`, `rpm_limit` |
| `GET /admin/keys` | List keys (secrets are never returned) |
| `GET /admin/keys/{id}` | Get one key |
| `DELETE /admin/keys/{id}` | Revoke a key |
| `GET /admin/keys/{id}/usage` | Requests, tokens and cost this month |
| `GET /admin/usage/summary` | Totals for a time range: requests, errors, cache hits, tokens, cost, savings, p50/p95 latency |
| `GET /admin/usage/series?step=5m` | The same totals per time bucket (step picked automatically if omitted) |
| `GET /admin/usage/breakdown?by=model` | Totals grouped by `key`, `model` or `provider`, biggest spend first |
| `GET /admin/requests?limit=50&before=` | Individual requests, newest first, paged by `next_before` |
| `GET /admin/routing` | Provider health, circuit breakers and per-target latency |

Report endpoints take `since` and `until` (RFC 3339, default the last 24 hours) and the filters
`key_id`, `model`, `provider`, `cache=hit|miss` and `status=error`.

### Admin console

The stack includes a web console at <http://localhost:3100>; sign in with the admin token
(`dev-admin-token-local` locally).

- **Overview**: requests, spend, cache savings, error rate and upstream latency for 1 hour to
  30 days, with breakdowns by model, provider and key
- **API keys**: create keys (the secret is shown once), budgets as meters, revoke with confirmation,
  per-key usage and recent requests
- **Requests**: every request with status, tokens, cost, latency and who served it; filter by
  errors, cache, model, key or provider
- **Routing**: provider health, breaker states and the latency each strategy routes on, refreshed every 5 s

The console never runs in the browser against the gateway: pages are rendered on the server and
the admin token sits only in an encrypted, `httpOnly` session cookie. See
[web/](web/) and [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md#admin-console-m6).

| Rejection | Status | `error.code` |
|---|---|---|
| No or unknown key | 401 | `missing_api_key` / `invalid_api_key` |
| Model not in the key's allowlist | 403 | `model_not_allowed` |
| Over the per-minute limit | 429 + `Retry-After` | `rate_limit_exceeded` |
| Monthly budget spent | 429 | `budget_exceeded` |

## Observability

The compose stack also starts Prometheus, Grafana and Jaeger. Its mock providers
have random latency and failures, so the graphs show something real. Generate traffic:

```bash
go run ./cmd/loadgen -key sy-Qm3x7a... -duration 5m -concurrency 8
```

- **Grafana**, http://localhost:3001: the "Switchyard — LLM gateway" dashboard shows request rate, error rate,
  p50/p95/p99 latency, time to first token per provider, provider calls by outcome, fallbacks,
  rejections by reason, tokens/s and spend per model.
- **Jaeger**, http://localhost:16686: one trace per request. Each provider attempt is a span
  (`chat mock-large`) with `gen_ai.*` attributes and token counts; a failed attempt followed by
  a fallback is easy to spot. Access logs carry the same `trace_id`.
- **Prometheus**, http://localhost:9090; raw metrics are at http://localhost:9464/metrics,
  a listener of their own, so the public port does not show traffic and spend.

| Metric | Labels | |
|---|---|---|
| `switchyard_http_requests_total` | route, status | Requests; route is the mux pattern, so cardinality stays bounded |
| `switchyard_http_request_duration_seconds` | route | Full request latency, to the last streamed byte |
| `switchyard_time_to_first_token_seconds` | provider | Streaming: request start to the first chunk sent |
| `switchyard_upstream_attempts_total` | provider, outcome | success, retryable_error, error, canceled |
| `switchyard_fallbacks_total` | model, from_provider | A target failed and the next one was tried |
| `switchyard_upstream_retries_total` | provider | Another attempt on the same target after a transient failure |
| `switchyard_upstream_skips_total` | provider, reason | Target passed over without a call: circuit_open, unhealthy |
| `switchyard_circuit_breaker_state` | provider, model, state | 1 for the breaker's current state: closed, half_open, open |
| `switchyard_provider_healthy` | provider | 1 while the provider passes its health checks |
| `switchyard_tokens_total` | provider, model, type | Prompt and completion tokens |
| `switchyard_cost_usd_total` | provider, model | Spend from the price table |
| `switchyard_rejections_total` | reason | unauthorized, model_not_allowed, rate_limited, budget_exceeded |
| `switchyard_usage_events_dropped_total` | | Usage events lost because the write buffer was full |

```yaml
telemetry:
  metrics_addr: ":9464"          # default; same as server.addr to share the public port
  metrics_path: /metrics
  tracing:
    enabled: true
    endpoint: http://jaeger:4318   # any OTLP/HTTP collector; OTEL_EXPORTER_OTLP_* env vars also work
    sample_ratio: 0.1              # parent-based: incoming sampled traces are always kept
```

## Caching

Two layers, checked in order:

| Layer | Matches | Storage |
|---|---|---|
| Exact | The same request: model, messages, parameters (field order and `stream` don't matter) | Redis, or memory |
| Semantic | Same model, parameters, system prompt and history; a **last user message** that means the same | PostgreSQL + pgvector, or memory |

```bash
go run ./cmd/switchyard -config configs/demo.yaml   # in-memory caches, mock embeddings

ask() { curl -si localhost:8080/v1/chat/completions -d "{\"model\":\"demo\",\"messages\":[{\"role\":\"user\",\"content\":\"$1\"}]}" | grep -i x-switchyard-cache; }
ask "Explain what an LLM gateway does"          # X-Switchyard-Cache: miss
ask "Explain what an LLM gateway does"          # X-Switchyard-Cache: exact-hit
ask "Please explain what an LLM gateway does"   # X-Switchyard-Cache: semantic-hit, Similarity: 0.9144
ask "Explain what an API gateway does"          # X-Switchyard-Cache: miss (different meaning, 0.86 < 0.9)
```

- **Per key by default.** A semantic hit returns the answer to someone else's question, so keys don't
  share entries unless `cache.shared: true`.
- **Streams too.** A streamed answer is reassembled and cached; a cached answer is replayed as SSE.
  Answers with tool calls are cached for non-streaming requests only.
- **Free hits.** A hit costs $0, still counts against the rate limit and is served even when the
  budget is spent. Usage reports show `cache_hits` and `saved_usd`.
- **Client control.** `Cache-Control: no-cache` skips the lookup but refreshes the entry;
  `no-store` bypasses the cache.
- **Fail-open.** If Redis, PostgreSQL or the embedding API is down, lookups count as misses.

```yaml
cache:
  shared: false
  exact:    { enabled: true, ttl: 1h }
  semantic:
    enabled: true
    ttl: 24h
    threshold: 0.95       # minimum cosine similarity; watch switchyard_cache_semantic_similarity to tune it
    embedding: { provider: openai, model: text-embedding-3-small, dimensions: 1536 }
```

## Using real providers

```bash
export OPENAI_API_KEY=... ANTHROPIC_API_KEY=...
go run ./cmd/switchyard -config configs/example.yaml
```

```python
from openai import OpenAI

client = OpenAI(base_url="http://localhost:8080/v1", api_key="sy-...")  # a gateway key, if auth is on
reply = client.chat.completions.create(
    model="smart",  # an alias: Anthropic first, OpenAI as fallback
    messages=[{"role": "user", "content": "Explain fallback routing in one sentence."}],
)
print(reply.choices[0].message.content)
```

## Configuration

```yaml
providers:
  - name: anthropic
    type: anthropic              # openai | anthropic | mock
    api_key_env: ANTHROPIC_API_KEY   # keys come from env, never from the file
    timeout: 30s                 # time to first response byte
  - name: openai
    type: openai
    api_key_env: OPENAI_API_KEY

    circuit_breaker:             # per provider model; defaults shown
      failure_threshold: 5       # consecutive 429/5xx/timeouts that open it
      open_timeout: 30s          # then one probe; a failed probe doubles the pause
      max_open_timeout: 5m
    health_check: { interval: 15s }  # GET /models in the background; off by default

models:
  - name: smart                  # what clients put in "model"
    strategy: fallback           # fallback (config order) | weighted | latency
    retry: { max_attempts: 2, initial_backoff: 100ms, max_backoff: 2s }  # per target
    targets:
      - { provider: anthropic, model: claude-sonnet-5-5, timeout: 60s }
      - { provider: openai,    model: gpt-4o, weight: 1 }

auth:
  enabled: true
  admin_token_env: SWITCHYARD_ADMIN_TOKEN

storage:                         # omit both for in-memory (dev only)
  postgres_dsn_env: DATABASE_URL # keys and usage events
  redis_addr: localhost:6379     # rate limits and spend counters

pricing:                         # USD per 1M tokens
  - { provider: anthropic, model: claude-sonnet-5-5, input: 3, output: 15 }
```

Clients can also address a model as `provider/model`, if an alias targets it or it has a price.
Any other name is a 404: budgets only work for models the gateway can price. A model without a
price costs $0 in reports, and the gateway warns about it at startup when auth is on.

The admin token must be at least 16 characters (`openssl rand -hex 32`). See
[SECURITY.md](SECURITY.md) for the threat model and what to check before exposing a gateway.

Full examples: [configs/demo.yaml](configs/demo.yaml), [configs/example.yaml](configs/example.yaml),
[configs/local.yaml](configs/local.yaml).

### Routing rules

| Upstream result | Retry same target | Next target | Counts against breaker |
|---|---|---|---|
| 2xx | | | resets it |
| 408, 5xx, network error, target timeout | yes, up to `retry.max_attempts` | yes | yes |
| 429 | no: it means slow down | yes | yes |
| Request the provider can't represent (e.g. images → text-only translator) | no | yes | no |
| Other 4xx | no | no: the request itself is wrong | no |
| Client disconnected | no | no | no |
| Stream already started | no switching; the error is sent in-stream | | yes |

Targets whose breaker is open or whose health check failed are skipped without a call. If that
leaves nothing, the answer is `503` with `Retry-After`; if health checks rule out every target,
they are ignored (it is likelier the checks are wrong than every provider). The admin API shows the
current state:

```bash
curl -s localhost:8080/admin/routing -H "Authorization: Bearer $SWITCHYARD_ADMIN_TOKEN"
# {"providers":[{"name":"primary","healthy":false,"last_error":"primary: status 503: ...",
#   "breakers":[{"model":"mock-large","state":"open","consecutive_failures":0,"open_until":"..."}]}, ...],
#  "models":[{"name":"auto","strategy":"latency","targets":[{"provider":"backup","latency_ms":212.4, ...}]}]}
```

## Architecture

```
cmd/switchyard      wiring, graceful shutdown
internal/config     YAML loading and validation
internal/api        OpenAI wire types
internal/sse        Server-Sent Events reader
internal/provider   Provider interface + openai, anthropic, mock adapters
internal/router     alias resolution, strategies, retries, circuit breakers, health checks
internal/server     HTTP handlers, auth, limits, admin API
internal/keys       virtual keys, hashing, lookup cache
internal/usage      cost calculation, async batched usage recorder
internal/limits     rate limiter and budgets (in-memory and Redis)
internal/storage    PostgreSQL store with embedded migrations
internal/telemetry  Prometheus metrics, OpenTelemetry tracing setup
internal/cache      exact and semantic response cache, stream assembly and replay
internal/embed      embeddings: OpenAI-compatible API, offline mock
internal/redisbatch shared Redis pipelines (natural batching)
cmd/loadgen         traffic generator for demos and smoke tests
web/                admin console: Next.js App Router, server-rendered
bench/              k6 benchmarks and their stand
deploy/helm/        Helm chart
```

Design notes and trade-offs: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Development

```bash
make test          # unit tests: go test -race ./...
make integration   # PostgreSQL + Redis tests in containers (needs Docker)
make up            # docker compose: gateway, PostgreSQL, Redis, Prometheus, Grafana, Jaeger
make lint          # golangci-lint
make cover         # coverage report
make web           # admin console: lint, types, tests, production build (needs pnpm)
make bench         # k6 overhead benchmark against the stand in bench/
```

## Deploying to Kubernetes

```bash
helm install switchyard deploy/helm/switchyard -f my-values.yaml
```

The chart ([deploy/helm/switchyard](deploy/helm/switchyard/README.md)) runs the gateway and the
console with a restricted security context, graceful rollouts, optional HPA, PodDisruptionBudget,
ServiceMonitor and Ingress. Tagged releases publish multi-arch images and the chart to GHCR.

To work on the console against the compose stack, stop its container and run it locally:

```bash
docker compose stop console
cd web && pnpm install
printf 'GATEWAY_URL=http://localhost:8080\nSESSION_SECRET=%s\n' "$(openssl rand -hex 32)" > .env.local
pnpm dev --port 3100
```

## License

MIT
