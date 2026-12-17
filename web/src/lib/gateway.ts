import "server-only";
import { redirect } from "next/navigation";
import { getToken } from "./session";
import type { Breakdown, Dimension, Key, KeyUsage, RequestPage, Routing, Series, Totals } from "./types";

// The data access layer: every call to the gateway goes through here, on the
// server, with the admin token from the session.

export const GATEWAY_URL = (process.env.GATEWAY_URL ?? "http://localhost:8080").replace(/\/$/, "");

export class GatewayError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

async function errorMessage(res: Response): Promise<string> {
  try {
    const body = (await res.json()) as { error?: { message?: string } };
    return body.error?.message ?? res.statusText;
  } catch {
    return res.statusText;
  }
}

/** Calls the admin API with a given token, without touching the session. */
export async function callWithToken<T>(token: string, path: string, init?: RequestInit): Promise<T> {
  let res: Response;
  try {
    res = await fetch(GATEWAY_URL + path, {
      ...init,
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json", ...init?.headers },
      cache: "no-store",
      signal: AbortSignal.timeout(10_000),
    });
  } catch (e) {
    throw new GatewayError(0, `gateway unreachable at ${GATEWAY_URL}: ${(e as Error).message}`);
  }
  if (!res.ok) throw new GatewayError(res.status, await errorMessage(res));
  return (res.status === 204 ? undefined : await res.json()) as T;
}

/** Calls the admin API as the signed-in admin; sends to /login without a valid session. */
async function call<T>(path: string, init?: RequestInit): Promise<T> {
  const token = await getToken();
  if (!token) redirect("/login");
  try {
    return await callWithToken<T>(token, path, init);
  } catch (e) {
    // A token the gateway no longer accepts (rotated) ends the session.
    if (e instanceof GatewayError && e.status === 401) redirect("/login?expired=1");
    throw e;
  }
}

export type ReportFilter = {
  since: string;
  until: string;
  key_id?: string;
  model?: string;
  provider?: string;
  cache?: "hit" | "miss";
  status?: "error";
};

function qs(params: Record<string, string | number | undefined>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== "") p.set(k, String(v));
  }
  return p.toString();
}

export const gateway = {
  keys: () => call<{ data: Key[] }>("/admin/keys").then((r) => r.data),
  key: (id: string) => call<Key>(`/admin/keys/${encodeURIComponent(id)}`),
  keyUsage: (id: string) => call<KeyUsage>(`/admin/keys/${encodeURIComponent(id)}/usage`),
  createKey: (body: {
    name: string;
    allowed_models: string[];
    monthly_budget_usd?: number;
    rpm_limit?: number;
  }) => call<Key>("/admin/keys", { method: "POST", body: JSON.stringify(body) }),
  revokeKey: (id: string) => call<void>(`/admin/keys/${encodeURIComponent(id)}`, { method: "DELETE" }),
  summary: (f: ReportFilter) => call<{ totals: Totals }>(`/admin/usage/summary?${qs(f)}`).then((r) => r.totals),
  series: (f: ReportFilter) => call<Series>(`/admin/usage/series?${qs(f)}`),
  breakdown: (f: ReportFilter, by: Dimension) => call<Breakdown>(`/admin/usage/breakdown?${qs({ ...f, by })}`),
  requests: (f: ReportFilter, before?: number, limit = 50) =>
    call<RequestPage>(`/admin/requests?${qs({ ...f, before, limit })}`),
  routing: () => call<Routing>("/admin/routing"),
};
