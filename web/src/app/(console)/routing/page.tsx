import type { Metadata } from "next";
import { Suspense } from "react";
import { AutoRefresh } from "@/components/auto-refresh";
import { Card, PageHeader } from "@/components/page-header";
import { Skeleton, Status } from "@/components/ui";
import { requestTime } from "@/lib/clock";
import { ago, duration } from "@/lib/format";
import { gateway } from "@/lib/gateway";
import type { BreakerState, Routing } from "@/lib/types";

export const metadata: Metadata = { title: "Routing" };

const STRATEGY = {
  fallback: "Fallback: in order, next on failure",
  weighted: "Weighted: drawn by weight",
  latency: "Latency: fastest first",
} as const;

export default function RoutingPage() {
  return (
    <>
      <PageHeader title="Routing" description="Provider health, circuit breakers and where each model alias sends traffic.">
        <AutoRefresh />
      </PageHeader>
      <Suspense fallback={<Skeleton className="h-96" />}>
        <RoutingState />
      </Suspense>
    </>
  );
}

function Breaker({ state, until, now }: { state: BreakerState; until?: string; now: number }) {
  if (state === "closed") return <Status tone="good">Closed</Status>;
  if (state === "half_open") return <Status tone="warning">Half-open, probing</Status>;
  const left = until ? Math.max(0, Date.parse(until) - now) : 0;
  return <Status tone="critical">Open{left ? `, retry in ${duration(left)}` : ""}</Status>;
}

function Health({ p, now }: { p: Routing["providers"][number]; now: number }) {
  if (!p.last_checked) return <Status tone="neutral">Not checked</Status>;
  return (
    <span className="flex flex-col gap-0.5">
      {p.healthy ? <Status tone="good">Healthy</Status> : <Status tone="critical">Unhealthy</Status>}
      <span className="text-xs text-ink-2">checked {ago(p.last_checked, now)}</span>
    </span>
  );
}

async function RoutingState() {
  const now = await requestTime();
  const routing = await gateway.routing();
  const providers = routing.providers.filter((p) => p.breakers.length > 0 || p.last_checked);
  const unhealthy = providers.filter((p) => p.last_checked && !p.healthy).length;
  const open = providers.flatMap((p) => p.breakers).filter((b) => b.state !== "closed").length;

  return (
    <div className="space-y-4">
      <p role="status" className="rounded-xl border border-line bg-surface px-4 py-3">
        {unhealthy === 0 && open === 0 ? (
          <Status tone="good">All providers healthy, every breaker closed</Status>
        ) : (
          <Status tone="critical">
            {unhealthy} unhealthy provider{unhealthy === 1 ? "" : "s"}, {open} breaker{open === 1 ? "" : "s"} not closed
          </Status>
        )}
      </p>
      <Card title="Providers">
        <div className="overflow-x-auto">
          <table className="tnum w-full min-w-[40rem] text-left whitespace-nowrap">
            <thead className="text-xs text-ink-2">
              <tr>
                <th className="pb-2 font-medium">Provider</th>
                <th className="pb-2 font-medium">Health check</th>
                <th className="pb-2 font-medium">Upstream model</th>
                <th className="pb-2 font-medium">Breaker</th>
                <th className="pb-2 text-right font-medium">Failures in a row</th>
              </tr>
            </thead>
            <tbody>
              {providers.map((p) =>
                (p.breakers.length ? p.breakers : [undefined]).map((b, i) => (
                  <tr key={`${p.name}/${b?.model ?? ""}`} className={i === 0 ? "border-t border-line" : ""}>
                    <td className="py-2.5 pr-4 align-top font-medium">{i === 0 ? p.name : ""}</td>
                    <td className="py-2.5 pr-4 align-top">
                      {i === 0 && <Health p={p} now={now} />}
                      {i === 0 && p.last_error && !p.healthy && (
                        <p className="mt-1 max-w-64 truncate text-xs text-ink-2" title={p.last_error}>
                          {p.last_error}
                        </p>
                      )}
                    </td>
                    <td className="py-2.5 pr-4 align-top font-mono text-xs">{b?.model ?? "–"}</td>
                    <td className="py-2.5 pr-4 align-top">{b ? <Breaker state={b.state} until={b.open_until} now={now} /> : <Status tone="neutral">Off</Status>}</td>
                    <td className="py-2.5 text-right align-top">{b?.consecutive_failures ?? "–"}</td>
                  </tr>
                )),
              )}
            </tbody>
          </table>
        </div>
      </Card>
      <div className="grid gap-4 xl:grid-cols-2">
        {routing.models.map((m) => {
          const totalWeight = m.targets.filter((t) => t.available).reduce((s, t) => s + t.weight, 0);
          return (
            <Card key={m.name} title={m.name} action={<span className="text-xs text-ink-2">{STRATEGY[m.strategy]}</span>}>
              <div className="overflow-x-auto">
              <table className="tnum w-full text-left whitespace-nowrap [&_td]:px-2 [&_td:first-child]:pl-0 [&_td:last-child]:pr-0 [&_th]:px-2 [&_th:first-child]:pl-0 [&_th:last-child]:pr-0">
                <thead className="text-xs text-ink-2">
                  <tr>
                    <th className="pb-2 font-medium">#</th>
                    <th className="pb-2 font-medium">Target</th>
                    {m.strategy === "weighted" && <th className="pb-2 text-right font-medium">Share</th>}
                    <th className="pb-2 text-right font-medium">Latency</th>
                    <th className="pb-2 text-right font-medium">Stream open</th>
                    <th className="pb-2 pl-4 font-medium">State</th>
                  </tr>
                </thead>
                <tbody>
                  {m.targets.map((t, i) => (
                    <tr key={`${t.provider}/${t.model}`} className="border-t border-line">
                      <td className="py-2 pr-2 text-ink-2">{i + 1}</td>
                      <td className="py-2 pr-2">
                        {t.provider} <span className="font-mono text-xs text-ink-2">{t.model}</span>
                      </td>
                      {m.strategy === "weighted" && (
                        <td className="py-2 text-right">{t.available && totalWeight ? `${Math.round((t.weight / totalWeight) * 100)}%` : "0%"}</td>
                      )}
                      <td className="py-2 text-right">{t.latency_ms != null ? duration(t.latency_ms) : "–"}</td>
                      <td className="py-2 text-right">{t.stream_open_ms != null ? duration(t.stream_open_ms) : "–"}</td>
                      <td className="py-2 pl-4">{t.available ? <Status tone="good">Available</Status> : <Status tone="critical">Skipped</Status>}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              </div>
              {m.strategy === "latency" && <p className="mt-2 text-xs text-ink-2">Latency is a moving average of recent requests; with no recent traffic, targets go in config order.</p>}
            </Card>
          );
        })}
      </div>
    </div>
  );
}
