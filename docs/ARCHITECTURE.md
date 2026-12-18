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
| `internal/router` | Model resolution, routing strategies, retries, timeouts, circuit breakers, health checks |
| `internal/server` | HTTP handlers, middleware, auth, limit enforcement, admin API |
| `internal/keys` | Virtual key model, generation and hashing, in-memory store, lookup cache |
| `internal/usage` | Usage events, pricing, asynchronous batched recorder |
| `internal/limits` | Rate limiter and monthly budgets, in-memory and Redis implementations |
| `internal/storage/postgres` | PostgreSQL implementation of the key and usage stores, embedded migrations |
| `internal/telemetry` | Prometheus metrics registry and OpenTelemetry tracer setup |
| `internal/cache` | Request fingerprints, exact and semantic lookups, stream assembly and replay |
| `internal/embed` | Embedding clients: any OpenAI-compatible `/embeddings` API, plus an offline mock |
| `internal/redisbatch` | Shared Redis pipelines for limits, budgets and the exact cache (natural batching) |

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

**What is retryable.** 408, 429, 5xx, transport errors and target timeouts move on to the next
target. Other 4xx errors mean the request itself is wrong and are returned immediately, except
"this provider cannot represent the request" (e.g. images for a text-only translator),
which is worth trying elsewhere. See "Resilience and routing (M5)" for retries on the same target.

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

**Every answer has a cost, even a cut-off one.** Providers report usage in the last chunk of a
stream, so a client that hangs up just before it would pay nothing. When the final usage is
missing, the gateway estimates it from the prompt and the chunks it relayed: about four bytes per
token, at least one token per chunk. Reported usage always wins over the estimate.

**One reading of a request.** `encoding/json` matches field names case-insensitively and most
providers don't, so `{"stream":true,"Stream":false}` could mean two things. Requests that spell a
field the gateway acts on differently are refused instead of guessed at.

**Budgets are checked before a request and charged after it**, because the cost is unknown until the
answer is complete. Requests already in flight when a budget runs out are still served, so a key
can overshoot by what it has running at once; `rpm_limit` bounds that.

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
and Redis and returns 503 naming the failing check (the error itself goes to the log: the endpoint is public), so an orchestrator stops sending traffic
without restarting a gateway that is only waiting for a dependency.

## Resilience and routing (M5)

Every request walks its alias's targets in an order the strategy picks. Before each call the
target must pass two gates, and after it the outcome feeds them back:

```
order targets (strategy) ─▶ for each: healthy? ─▶ breaker allows? ─▶ call (timeout) ─┬─ ok ─▶ breaker closes, latency EWMA updated
                                 │ no              │ no                                ├─ 5xx / timeout ─▶ breaker +1 ─▶ backoff, retry same target
                                 └─ skip ◀─────────┘                                   ├─ 429 ─▶ breaker +1 ─▶ next target
                                                                                       └─ other 4xx ─▶ return to client
nothing called at all ─▶ 503 + Retry-After (soonest breaker probe)
```

**Breakers count consecutive failures, per provider model.** Five 429/5xx/timeouts in a row open
it; one success resets the count. This is Envoy's outlier detection rather than Hystrix's error
rate over a window: it needs no minimum traffic to mean something, and "five in a row" is easy to
explain in an incident review. It is keyed by provider *and* model because providers overload one
model at a time; `anthropic/claude-sonnet` can be down while `anthropic/claude-haiku` is fine. Aliases
and direct `provider/model` requests share the same breaker.

**Half-open lets exactly one probe through.** After `open_timeout` the next request is the probe;
others keep being routed elsewhere until it answers. A failed probe doubles the pause, capped at
`max_open_timeout`, so a provider that is down for an hour gets a probe every few minutes, not every
30 seconds. A probe whose client disconnected is released without a verdict.

**Health checks are a second, independent signal.** Breakers learn only from real traffic, so a
provider nobody routes to (a fallback that is rarely reached) could be dead without anyone knowing
until the moment it is needed. Background `GET /models` probes cost no tokens and catch that.
Two failures in a row take a provider out of rotation. If checks rule out *every* target of a
route, they are ignored: Envoy calls this panic mode, and a broken health endpoint should not
take down a gateway whose providers still answer chat requests.

**Retries stay on the same target only for transient errors.** 5xx, transport errors and
timeouts are retried up to `retry.max_attempts` with exponential backoff and full jitter
(uniform in `[0, min(max, initial·2ⁿ)]`), so clients that failed together do not retry together.
429 is never retried on the same target: it means "slow down", and the next target is a better use
of the request's time. Retries check the breaker again, so a breaker that opened during a retry
loop stops it.

**A target timeout covers what can still be undone.** For a plain request it bounds the whole
response. For a stream it bounds opening it (response headers): once tokens are flowing, falling
back would corrupt the answer, so a slow stream is left alone. A timed-out attempt becomes a
transport-level provider error, so it is retried, falls back and counts against the breaker like
any other outage.

**Strategies decide the order, never the set.** Every target stays in the list as a fallback.
- `fallback`: config order.
- `weighted`: the first target is drawn by weight among targets that are available now, so when
  one breaker opens its share moves to the others directly instead of costing a failed hop.
- `latency`: lowest exponentially weighted average (α = 0.3) of successful attempt time first,
  kept separately for completions (whole answer) and streams (time to open): a slow provider
  opens a stream quickly, and mixing the two made it look fast for completions in the live test.
  A figure older than a minute counts as unknown and unknown sorts first, so a target that lost
  the race gets one request to re-measure it about once a minute. Without that, a provider that
  was slow once would never be tried again.

**What was tested.** Breaker transitions, backoff values and the latency strategy run against a
fake clock, so the tests are exact and take milliseconds. The live stack has a mock provider that
goes down for 45 s every 4 minutes under load; the Grafana "Resilience" row shows it leave and
rejoin rotation.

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

## Admin console (M6)

```
browser ──HTML/RSC──▶ web (Next.js server) ──Bearer admin token──▶ gateway /admin/*
          cookie: sealed session                                       │
                                                         Reporter ─────┴─▶ PostgreSQL usage_events
```

**Reports are computed by the store.** `usage.Reporter` (`Total`, `Series`, `Breakdown`, `Events`)
has two implementations: the in-memory store for tests and demos, and PostgreSQL, where one query
aggregates each report (`count(*) FILTER`, `percentile_cont ... FILTER (WHERE cache = '')`,
`date_bin` for buckets). Latency percentiles cover provider-served requests only: cache hits take
about a millisecond and would make the upstream look faster than it is. Empty buckets are filled
in Go, so a chart gets a point for every step. Both implementations run the same contract test
(`internal/usage/usagetest`), the PostgreSQL one against a real database, so they cannot drift.

**A BRIN index on `created_at`.** Usage events are appended in time order, so a block-range index
of a few kilobytes narrows a time-range scan as well as a btree that would grow with the table and
slow down every `COPY`. Reports cap the range (93 days), buckets (1,000) and page size (500).

**The request log pages by id, not offset.** `before=<id>` with `ORDER BY id DESC` stays fast deep
into the table and does not skip or repeat rows when new events arrive between pages.

**The browser never holds the admin token.** The console is a server-rendered Next.js app: pages
and server actions call the gateway from the Next.js server. At sign-in the token is checked
against the gateway, then sealed (iron-session, AES-256-GCM) into an `httpOnly`, `SameSite=Strict`
cookie for 8 hours. A request with no cookie is redirected by `proxy.ts` before rendering; a
cookie the gateway rejects (token rotated) ends the session. Server actions carry Next.js's origin
check, and `SameSite=Strict` covers the rest of CSRF.

**Static shell, streamed data.** With Cache Components the layout and navigation are prerendered
and each page's data streams in under a `<Suspense>` boundary. Anything request-specific (cookies,
search params, the current time via `io()`) is read inside one, so the build fails if a page
would accidentally block or freeze request data into the shell.

**URLs are state.** Time range, filters and the log cursor live in search params, so every view
is a link and the back button works. All times are shown in UTC, matching the gateway's logs,
and identical whether rendered on the server or in the browser.

**Charts follow a validated palette.** Three series colours tested for colour-vision deficiencies
in both themes, status colours always paired with an icon and a word, one y-axis per chart, a
crosshair readout that works with the keyboard, and a table view for every chart.

## Performance (M7)

**Measured, then changed.** The first load test showed the full stack (auth, limits, budgets,
cache, usage) saturating two CPUs at about 3,000 requests per second while Redis and PostgreSQL
sat mostly idle. A CPU profile (`server.debug_addr` serves pprof on a private port) put 40% of
the time in system calls and a quarter in the Redis client: every request made four separate
round trips (rate limit, cache lookup, cache store, budget increment), each costing about as
much CPU as the upstream call itself.

**Natural batching for Redis.** `internal/redisbatch` queues commands from all goroutines; a
worker sends whatever has queued up in one pipeline and hands each caller its own result and
error. A lone command goes out at once, so idle latency does not change; under load one write
and one read carry many commands. Callers keep their synchronous API, so rate limits stay exact
and cache semantics are unchanged. Four workers was the best setting: one worker builds larger
batches but serialises round trips and falls behind sooner. With it the same two CPUs sustain
4,000 requests per second with p99 at 76 ms, where before they fell behind (p99 95 ms and
requests the load generator could not send in time); the saturation point moved from about
3,000 to between 4,000 and 5,000. Full numbers and method: [bench/README.md](../bench/README.md).

**Where it stops.** Past saturation, latency grows without bound because the gateway accepts
everything; capacity comes from more replicas (the Helm chart's HPA scales on CPU). Admission
control that answers 503 early under overload is a possible next step.
