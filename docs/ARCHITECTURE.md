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
| `internal/server` | HTTP handlers, middleware, error mapping |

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
`log/slog`. The only dependency in M1 is `gopkg.in/yaml.v3`.
