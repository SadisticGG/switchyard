// Shapes of the gateway's admin API. Money is in USD, times are ISO 8601.

export type Key = {
  id: string;
  name: string;
  prefix: string;
  allowed_models: string[];
  monthly_budget_usd: number | null;
  rpm_limit: number | null;
  created_at: string;
  revoked_at: string | null;
  secret?: string; // only in the response that created the key
};

export type KeyUsage = {
  key_id: string;
  period_start: string;
  requests: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  cache_hits: number;
  saved_usd: number;
  monthly_budget_usd: number | null;
};

export type Totals = {
  requests: number;
  errors: number;
  cache_hits: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  saved_usd: number;
  latency_p50_ms: number;
  latency_p95_ms: number;
};

export type Bucket = Totals & { start: string };

export type Series = {
  since: string;
  until: string;
  step_seconds: number;
  buckets: Bucket[];
};

export type Dimension = "key" | "model" | "provider";

export type Breakdown = {
  by: Dimension;
  groups: (Totals & { key: string })[];
};

export type RequestRecord = {
  id: number;
  key_id: string;
  request_id: string;
  model: string;
  provider: string;
  upstream_model: string;
  status: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  saved_usd: number;
  latency_ms: number;
  streamed: boolean;
  cache: "" | "exact" | "semantic";
  created_at: string;
};

export type RequestPage = { data: RequestRecord[]; next_before: number | null };

export type BreakerState = "closed" | "half_open" | "open";

export type Routing = {
  providers: {
    name: string;
    healthy: boolean;
    last_checked?: string;
    last_error?: string;
    breakers: { model: string; state: BreakerState; consecutive_failures: number; open_until?: string }[];
  }[];
  models: {
    name: string;
    strategy: "fallback" | "weighted" | "latency";
    targets: {
      provider: string;
      model: string;
      weight: number;
      available: boolean;
      latency_ms?: number;
      stream_open_ms?: number;
    }[];
  }[];
};
