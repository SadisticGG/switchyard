# Security

## Reporting a vulnerability

Please use GitHub's private reporting ("Report a vulnerability" on the Security tab) rather than a
public issue.

## Who is trusted with what

| Who | Can | Cannot |
|---|---|---|
| Anyone who reaches the port | `/healthz`, `/readyz` (names of failing dependencies only) | Anything else when `auth.enabled` is true |
| A key holder | Use its models within its rate limit and budget | See other keys' data or cached answers, avoid billing, reach models that are not configured |
| The admin token | Manage keys, read usage | Read key secrets: only SHA-256 hashes are stored |
| The operator | The config and its secrets | |

## Before exposing a gateway

- Set `auth.enabled: true`. Without it anyone who reaches the gateway can spend on it.
- Generate the admin token: `openssl rand -hex 32`. Failed attempts are not throttled, its length is
  the protection; shorter than 16 characters is refused.
- Terminate TLS in front of both the gateway and the console. Keys and tokens travel in headers.
- Keep the metrics port (9464) and `server.debug_addr` private.
- Price every model. Budgets cannot limit a model without a price; the gateway warns at startup.
- Do not deploy `docker-compose.yml`: its passwords are public. It binds to 127.0.0.1 for that reason.

## Known limits

- Rate limits and budgets fail open when Redis or PostgreSQL is down; authentication fails closed.
- Budgets are charged after the answer, so requests in flight can overshoot them.
- A revoked key keeps working on other replicas for up to `auth.key_cache_ttl` (30 s by default).
- `cache.shared: true` lets keys see answers to each other's similar questions. It is off by default.
- The console's Content-Security-Policy allows inline scripts, which Next.js needs for static pages.
