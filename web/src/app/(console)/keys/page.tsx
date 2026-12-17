import type { Metadata } from "next";
import Link from "next/link";
import { Suspense } from "react";
import { CreateKeyForm } from "@/components/create-key-form";
import { PageHeader } from "@/components/page-header";
import { Empty, Meter, Skeleton, Status } from "@/components/ui";
import { requestTime } from "@/lib/clock";
import { ago, count, usd } from "@/lib/format";
import { gateway } from "@/lib/gateway";

export const metadata: Metadata = { title: "API keys" };

export default function KeysPage() {
  return (
    <Suspense fallback={<Skeleton className="h-96" />}>
      <Keys />
    </Suspense>
  );
}

/** The start of the current UTC month: budgets reset there. */
function monthStart(now: number): string {
  const d = new Date(now);
  return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 1)).toISOString();
}

async function Keys() {
  const now = await requestTime();
  const [keys, routing, month] = await Promise.all([
    gateway.keys(),
    gateway.routing(),
    gateway.breakdown({ since: monthStart(now), until: new Date(now).toISOString() }, "key"),
  ]);
  const spend = new Map(month.groups.map((g) => [g.key, g]));
  const active = keys.filter((k) => !k.revoked_at).length;
  keys.sort((a, b) => Number(Boolean(a.revoked_at)) - Number(Boolean(b.revoked_at)) || b.created_at.localeCompare(a.created_at));

  return (
    <>
      <PageHeader title="API keys" description={`${active} active of ${keys.length}. Spend is for the current month, when budgets reset.`}>
        <CreateKeyForm models={routing.models.map((m) => m.name)} />
      </PageHeader>
      {keys.length === 0 ? (
        <Empty title="No keys yet">Create one for each team or app that calls the gateway.</Empty>
      ) : (
        <div className="overflow-x-auto rounded-xl border border-line bg-surface">
          <table className="tnum w-full min-w-[48rem] text-left">
            <thead className="text-xs text-ink-2">
              <tr className="border-b border-line">
                <th className="px-4 py-2 font-medium">Name</th>
                <th className="px-4 py-2 font-medium">Key</th>
                <th className="px-4 py-2 font-medium">Models</th>
                <th className="w-56 px-4 py-2 font-medium">Spend this month</th>
                <th className="px-4 py-2 text-right font-medium">Requests</th>
                <th className="px-4 py-2 text-right font-medium">Rate limit</th>
                <th className="px-4 py-2 font-medium">Created</th>
                <th className="px-4 py-2 font-medium">Status</th>
              </tr>
            </thead>
            <tbody>
              {keys.map((k) => {
                const used = spend.get(k.id);
                const cost = used?.cost_usd ?? 0;
                return (
                  <tr key={k.id} className={`border-b border-line last:border-0 ${k.revoked_at ? "text-ink-2" : ""}`}>
                    <td className="px-4 py-2.5 font-medium whitespace-nowrap">
                      <Link href={`/keys/${encodeURIComponent(k.id)}`} className="hover:underline">
                        {k.name}
                      </Link>
                    </td>
                    <td className="px-4 py-2.5 font-mono text-xs whitespace-nowrap text-ink-2">{k.prefix}…</td>
                    <td className="px-4 py-2.5 text-ink-2">{k.allowed_models.length ? k.allowed_models.join(", ") : "All"}</td>
                    <td className="px-4 py-2.5">
                      {k.monthly_budget_usd != null ? (
                        <div className="space-y-1">
                          <p className="whitespace-nowrap">
                            {usd(cost)} <span className="text-ink-2">of {usd(k.monthly_budget_usd)}</span>
                          </p>
                          <Meter value={cost} max={k.monthly_budget_usd} label={`${k.name} budget used`} />
                        </div>
                      ) : (
                        <p className="whitespace-nowrap">
                          {usd(cost)} <span className="text-ink-2">· no budget</span>
                        </p>
                      )}
                    </td>
                    <td className="px-4 py-2.5 text-right">{count(used?.requests ?? 0)}</td>
                    <td className="px-4 py-2.5 text-right text-ink-2">{k.rpm_limit ? `${count(k.rpm_limit)}/min` : "–"}</td>
                    <td className="px-4 py-2.5 whitespace-nowrap text-ink-2">{ago(k.created_at, now)}</td>
                    <td className="px-4 py-2.5">
                      {k.revoked_at ? (
                        <Status tone="neutral">Revoked</Status>
                      ) : k.monthly_budget_usd != null && cost >= k.monthly_budget_usd ? (
                        <Status tone="critical">Over budget</Status>
                      ) : (
                        <Status tone="good">Active</Status>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
