// Time ranges and filters live in the URL, so every view is a shareable link
// and the browser's back button works.

export const RANGES = {
  "1h": { label: "Last hour", ms: 3_600_000 },
  "6h": { label: "Last 6 hours", ms: 6 * 3_600_000 },
  "24h": { label: "Last 24 hours", ms: 24 * 3_600_000 },
  "7d": { label: "Last 7 days", ms: 7 * 86_400_000 },
  "30d": { label: "Last 30 days", ms: 30 * 86_400_000 },
} as const;

export type RangeKey = keyof typeof RANGES;
export const DEFAULT_RANGE: RangeKey = "24h";

export type SearchParams = Record<string, string | string[] | undefined>;

export function param(sp: SearchParams, name: string): string | undefined {
  const v = sp[name];
  const s = Array.isArray(v) ? v[0] : v;
  return s === undefined || s === "" ? undefined : s;
}

export function rangeKey(sp: SearchParams): RangeKey {
  const r = param(sp, "range");
  return r && r in RANGES ? (r as RangeKey) : DEFAULT_RANGE;
}

/** The [since, until) window of a range ending now. */
export function timeWindow(range: RangeKey, now: number): { since: string; until: string } {
  return {
    since: new Date(now - RANGES[range].ms).toISOString(),
    until: new Date(now).toISOString(),
  };
}

export type Filters = {
  key_id?: string;
  model?: string;
  provider?: string;
  cache?: "hit" | "miss";
  status?: "error";
};

/** Reads the report filters from search params, dropping unknown values. */
export function filters(sp: SearchParams): Filters {
  const cache = param(sp, "cache");
  return {
    key_id: param(sp, "key"),
    model: param(sp, "model"),
    provider: param(sp, "provider"),
    cache: cache === "hit" || cache === "miss" ? cache : undefined,
    status: param(sp, "status") === "error" ? "error" : undefined,
  };
}

/** Builds a URL for path with sp changed by patch; undefined removes a param. */
export function withParams(path: string, sp: SearchParams, patch: Record<string, string | undefined>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(sp)) {
    const s = Array.isArray(v) ? v[0] : v;
    if (s) p.set(k, s);
  }
  for (const [k, v] of Object.entries(patch)) {
    if (v === undefined || v === "") p.delete(k);
    else p.set(k, v);
  }
  const q = p.toString();
  return q ? `${path}?${q}` : path;
}
