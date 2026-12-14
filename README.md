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
- **Model aliases with fallback**: `smart → [claude, gpt]`; retries the next target on 429, 5xx and network errors
- **Streaming**: SSE pass-through, plus live Anthropic → OpenAI stream translation
- **Direct addressing**: `"model": "anthropic/claude-sonnet-5-5"`
- **Production basics**: structured JSON logs, request IDs, panic recovery, graceful shutdown, distroless image
- **Lossless pass-through**: fields the gateway doesn't model (tools, `response_format`) still reach OpenAI-compatible upstreams

See [docs/ROADMAP.md](docs/ROADMAP.md) for what comes next: virtual keys, cost tracking, budgets,
rate limits, Prometheus/OpenTelemetry, semantic caching and an admin UI.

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

Streaming:

```bash
curl -N localhost:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"demo","stream":true,"messages":[{"role":"user","content":"Stream this"}]}'
```

With Docker:

```bash
docker build -t switchyard .
docker run --rm -p 8080:8080 switchyard
```

## Using real providers

```bash
export OPENAI_API_KEY=... ANTHROPIC_API_KEY=...
go run ./cmd/switchyard -config configs/example.yaml
```

```python
from openai import OpenAI

client = OpenAI(base_url="http://localhost:8080/v1", api_key="unused")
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

models:
  - name: smart                  # what clients put in "model"
    targets:                     # tried in order
      - { provider: anthropic, model: claude-sonnet-5-5 }
      - { provider: openai,    model: gpt-4o }
```

Full examples: [configs/demo.yaml](configs/demo.yaml), [configs/example.yaml](configs/example.yaml).

### Fallback rules

| Upstream result | Behaviour |
|---|---|
| 2xx | Returned to the client |
| 408, 429, 5xx, network error | Next target is tried |
| Request the provider can't represent (e.g. images → text-only translator) | Next target is tried |
| Other 4xx | Returned immediately, the request itself is wrong |
| Stream already started | No switching; the error is sent in-stream |

## Architecture

```
cmd/switchyard      wiring, graceful shutdown
internal/config     YAML loading and validation
internal/api        OpenAI wire types
internal/sse        Server-Sent Events reader
internal/provider   Provider interface + openai, anthropic, mock adapters
internal/router     alias resolution and fallback
internal/server     HTTP handlers and middleware
```

Design notes and trade-offs: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Development

```bash
make test    # go test -race ./...
make lint    # golangci-lint
make cover   # coverage report
```

## License

MIT
