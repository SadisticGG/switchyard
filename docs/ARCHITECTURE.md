# Architecture

```
            OpenAI-compatible request
client ───────────────────────────────▶ ┌───────────────────────────┐
                                        │  server (net/http)        │
                                        │  request-id → log → recover│
                                        └────────────┬──────────────┘
                                                     │ api.ChatRequest
                                        ┌────────────▼──────────────┐
                                        │  router                   │
                                        │  alias → [targets...]     │
                                        │  fallback on retryable err│
                                        └───┬─────────┬─────────┬───┘
                                            │         │         │
                                     ┌──────▼──┐ ┌────▼─────┐ ┌─▼────┐
                                     │ openai  │ │anthropic │ │ mock │  provider.Provider
                                     └──────┬──┘ └────┬─────┘ └──────┘
                                            ▼         ▼
                                    OpenAI / Gemini  Anthropic
                                    Ollama / vLLM    Messages API
```

## Packages

| Package | Responsibility |
|---|---|
| `cmd/switchyard` | Wiring: config → providers → router → HTTP server, graceful shutdown |
| `internal/config` | YAML config loading, defaults, validation |
| `internal/api` | OpenAI wire types (requests, responses, chunks, errors) |
| `internal/sse` | Minimal Server-Sent Events reader |
| `internal/provider` | `Provider` interface, provider errors, adapters (openai, anthropic, mock) |
| `internal/router` | Model resolution and ordered fallback |
| `internal/server` | HTTP handlers, middleware, auth, limit enforcement, admin API |
| `internal/keys` | Virtual key model, generation and hashing, in-memory store, lookup cache |
| `internal/usage` | Usage events, pricing, asynchronous batched recorder |
| `internal/limits` | Rate limiter and monthly budgets, in-memory and Redis implementations |
| `internal/storage/postgres` | PostgreSQL implementation of the key and usage stores, embedded migrations |
| `internal/telemetry` | Prometheus metrics registry and OpenTelemetry tracer setup |
| `internal/cache` | Request fingerprints, exact and semantic lookups, stream assembly and replay |
| `internal/embed` | Embedding clients: any OpenAI-compatible `/embeddings` API, plus an offline mock |

## Request lifecycle (with auth)

```
request ─▶ server span ─▶ request-id ─▶ access log + metrics ─▶ recover ─▶ authenticate ─▶ parse
        ─▶ allowlist ─▶ rate limit (Redis) ─▶ cache lookup ─┬─ hit ─▶ response (cost 0, saving recorded)
                                                             └─ miss ─▶ budget (Redis) ─▶ router ─▶ provider
        ─▶ response ─▶ cost = usage × price ─▶ budget += cost ─▶ recorder ⇢ PostgreSQL (batched)
                    └▶ cache write (background) ⇢ Redis / pgvector
```

## Key decisions

**The OpenAI format is the lingua franca.** Every SDK and tool already speaks it, so the gateway
accepts it and every provider adapter returns it. Adding a provider means writing one translator,
not touching the rest of the system.

**Lossless passthrough for OpenAI-compatible upstreams.** The original request body is kept
(`ChatRequest.Raw`) and only `model` is rewritten. Fields the gateway does not model yet
(tools, `response_format`, images) still reach providers that understand them.

**Fallback only before the first byte.** For streaming requests the router switches providers
only while opening the stream. Once tokens reach the client, switching would produce a corrupted
answer, so errors are reported in-stream instead.

**What is retryable.** 408, 429, 5xx and transport errors move on to the next target.
Other 4xx errors mean the request itself is wrong and are returned immediately, except
"this provider cannot represent the request" (e.g. images for a text-only translator),
which is worth trying elsewhere.

**Timeouts.** Provider HTTP clients use `ResponseHeaderTimeout`, not `Client.Timeout`:
a long stream must not be cut off, but a provider that never answers must be.

**Standard library first.** Routing uses Go 1.22+ `http.ServeMux` patterns and logging uses
`log/slog`. Runtime dependencies are the YAML parser, `pgx`, `go-redis`, the Prometheus client
and OpenTelemetry.

## Keys, usage and limits (M2)

**Hashed keys.** Keys are 192 random bits; only their SHA-256 is stored. A slow password hash
(bcrypt, argon2) would add latency to every request and buys nothing: there is no low-entropy
secret to brute-force. Lookups are cached for `key_cache_ttl` (30s). Revocation clears this
instance's cache immediately; other instances notice within the TTL.

**Money in integers.** Costs are `int64` micro-USD. A price in USD per million tokens is
numerically micro-USD per token, so the cost is one multiply, and sums never drift the way floats do.

**Usage is written off the request path.** Handlers push events into a buffered channel; a single
worker writes them in batches with PostgreSQL `COPY`, flushing every second or every 200 events,
and on shutdown. If the database stalls and the buffer fills, events are dropped and counted,
never blocking traffic. Shutdown order is: stop HTTP → wait for in-flight requests → flush
the recorder → close storage.

**Streams are billed too.** The gateway asks OpenAI-compatible upstreams for a final usage chunk
(`stream_options.include_usage`) and hides it from clients that did not ask for it. Anthropic
reports usage in `message_start` / `message_delta` events, which the translator accumulates.

**Budgets are soft, by design.** The check happens before a request, the cost is known only after.
Concurrent in-flight requests can overshoot a budget by their own cost. A hard limit would need
reservations based on `max_tokens`, which mostly over-reserves; this trade-off is common in
production gateways.

**Counters in Redis, truth in PostgreSQL.** Spend counters live in Redis (`sy:spend:{key}:{YYYY-MM}`)
so every instance sees the same number in one round-trip. A missing counter (new month, Redis
flushed) is rebuilt from `SUM(cost_micros)` in PostgreSQL with `SETNX`, so concurrent instances
cannot double-initialise it. Increments only apply to existing counters, so nothing is counted twice.

**Rate limits use fixed one-minute windows** (`INCR` + `PEXPIRE` in one Lua script). Simple and
cheap; the known weakness is a burst of up to 2× the limit around a window boundary. A sliding
window or GCRA would fix that and is a possible follow-up.

**Fail-open for limits, fail-closed for auth.** If Redis or the database cannot answer a limit or
budget check, the request proceeds and the error is logged: an accounting outage should not take
LLM traffic down. If a key cannot be looked up, the request is rejected with 503: serving an
unidentified caller is not acceptable.

**Migrations are embedded** in the binary and applied at startup inside one transaction, guarded
by a PostgreSQL advisory lock so several instances can start at once.

## Observability (M3)

**Metrics on a private registry.** `telemetry.Metrics` owns its Prometheus registry instead of the
global one, so tests create as many as they like and nothing from imported libraries leaks in.
Every method is safe on a nil receiver: the server and router call it unconditionally and
tests that don't care about metrics pass nothing.

**Bounded label cardinality.** The `route` label is the matched `ServeMux` pattern
(`POST /v1/chat/completions`, `GET /admin/keys/{id}`), never the raw path, and unmatched
requests share one `unmatched` value. Key IDs are deliberately not labels: per-key numbers live in
PostgreSQL and the admin API, where an unbounded number of keys costs nothing.

**What latency means for an LLM gateway.** Total request time mostly measures how long the model
talks. The numbers that show gateway or provider trouble are time to first token (streaming)
and per-attempt latency by provider, so both are separate histograms with buckets up to 60s.

**One span per provider attempt.** The router opens a client span `chat {model}` for each target
it tries, with OpenTelemetry GenAI attributes (`gen_ai.provider.name`, `gen_ai.request.model`,
`gen_ai.usage.input_tokens`...) plus the alias and attempt number. A fallback shows up in Jaeger
as a red span followed by a green one under the same request. For streams the span stays open
until the stream is closed, so it covers the whole generation and carries the final token counts.
`otelhttp` adds the raw HTTP span underneath and propagates `traceparent` upstream.

**Sampling.** Parent-based ratio sampling: a request that arrives with a sampled trace is always
recorded, so a caller's trace is never cut in half; for new traces `sample_ratio` applies.
With tracing disabled the global no-op provider makes spans essentially free.

**Liveness vs readiness.** `/healthz` answers while the process runs; `/readyz` pings PostgreSQL
and Redis and returns 503 with the failing check, so an orchestrator stops sending traffic
without restarting a gateway that is only waiting for a dependency.

## Caching (M4)

**What a key covers.** The request body is decoded into maps and re-encoded: `encoding/json`
sorts map keys, so field order and whitespace don't change the key, and `UseNumber` keeps
`0.7` from becoming `0.69999`. `stream`, `stream_options` and `user` are dropped because they
change how an answer is delivered, not what it says. The key is a SHA-256 of that, prefixed
with a scope (the API key ID, or `global` with `cache.shared`) and a format version.

**What semantic matching may fuzz.** Only the text of the final user message. Its context key
hashes everything else — model, parameters, system prompt, earlier turns — so "and in French?"
in two different conversations never collide. Requests ending in an assistant or tool message,
or with images, get exact matching only.

**The threshold is the product decision.** Similarity is not meaning. The offline mock embedder
rates "List *three* ways to reduce cloud costs" and "List *five* ways..." at 0.86, and
"Explain what an *LLM* gateway does" vs "...an *API* gateway..." at 0.86: a cache that answers
one with the other is wrong, not fast. Real embedding models separate these better but not
perfectly, which is why the default is a conservative 0.95, keys don't share entries, and the
nearest-match similarity of every lookup (hit or miss) is exported as a histogram for tuning.

**Why streams are reassembled.** Most chat traffic streams, so a cache that only stores
non-streaming answers would rarely hit. While forwarding chunks the server feeds them to an
`Assembler` that rebuilds the `chat.completion`; on a clean end of stream it is cached. It gives
up on anything it cannot represent exactly (tool-call deltas, unknown fields, truncated
streams). A hit for a streaming request is replayed as role, content, finish and usage chunks.

**Off the hot path.** Writes happen in background goroutines bounded by a semaphore; when it is
full a write is dropped (and counted) rather than delaying responses. Shutdown waits for pending
writes after HTTP has drained. Every cache failure is a logged miss.

**pgvector without a fixed dimension.** The semantic table is created at startup, not by a
migration, so a gateway without the semantic cache runs on any PostgreSQL. The `embedding`
column is an untyped `vector`, so switching embedding models needs no schema change. HNSW
indexes need a fixed dimension, so each dimension in use gets a partial expression index:
`USING hnsw ((embedding::vector(1536)) vector_cosine_ops) WHERE dims = 1536`; queries repeat
the same cast so the planner can use it (pgvector indexes up to 2,000 dimensions; larger
vectors are scanned).

**Filtered vector search.** Lookups filter by context key and order by distance, and PostgreSQL
picks between two plans (checked with `EXPLAIN ANALYZE` on 20,000 rows):

- *Many small contexts* (per-key caches, varied system prompts): the `(context_key, expires_at)`
  btree returns the context's few rows and they are sorted by distance, about 0.1 ms.
- *One large context* (many users behind one system prompt with `shared: true`): an HNSW index
  scan in distance order, filtering by context and expiry, about 1 ms.

The second plan has a trap. A plain HNSW scan considers only `ef_search` (40) candidates, so when
the nearest vectors belong to other contexts it returns nothing although this context has rows.
Lookups set `hnsw.iterative_scan = strict_order` (pgvector 0.8+, per transaction) so the scan keeps
walking the graph, which fixes most cases. It does not fix all of them: identical vectors link
mostly to each other, and 500 copies of one prompt in another context (many keys asking the same
question) formed a clique the scan never left. Reproduced on 5,000 + 500 rows:

| Foreign rows near the query | Plain HNSW | Iterative scan | With fallback |
|---|---|---|---|
| Near duplicates | not found | found (most runs) | found |
| Exact duplicates | not found | not found | found |

So when the index scan returns nothing, the lookup runs the same query with `ORDER BY (distance) + 0`,
an expression the index cannot serve, which reads the context through the btree and computes every
distance. It is exact, slower for a large context, and only runs when the index came back empty.
An integration test builds both cases, asserts via `EXPLAIN` that the HNSW index is chosen, and
checks that the lookup still finds the context's entry.

**Field order kept.** Entries are stored as `JSON`, not `JSONB`, which would sort the keys of the
cached body. (Whitespace is not kept: `encoding/json` compacts embedded raw JSON.)
