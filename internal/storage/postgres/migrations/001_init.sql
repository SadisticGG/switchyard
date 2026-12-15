CREATE TABLE api_keys (
    id                    TEXT PRIMARY KEY,
    name                  TEXT        NOT NULL,
    key_hash              BYTEA       NOT NULL UNIQUE,
    key_prefix            TEXT        NOT NULL,
    allowed_models        TEXT[]      NOT NULL DEFAULT '{}',
    monthly_budget_micros BIGINT      CHECK (monthly_budget_micros >= 0),
    rpm_limit             INTEGER     CHECK (rpm_limit > 0),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at            TIMESTAMPTZ
);

CREATE TABLE usage_events (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key_id            TEXT REFERENCES api_keys (id),
    request_id        TEXT        NOT NULL,
    model             TEXT        NOT NULL,
    provider          TEXT        NOT NULL,
    upstream_model    TEXT        NOT NULL,
    status            INTEGER     NOT NULL,
    prompt_tokens     INTEGER     NOT NULL,
    completion_tokens INTEGER     NOT NULL,
    cost_micros       BIGINT      NOT NULL,
    latency_ms        INTEGER     NOT NULL,
    streamed          BOOLEAN     NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL
);

-- Budget checks and per-key reports filter by key and time range.
CREATE INDEX usage_events_key_created_idx ON usage_events (key_id, created_at);
