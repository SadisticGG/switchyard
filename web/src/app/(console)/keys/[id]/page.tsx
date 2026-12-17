import type { Metadata } from "next";
import Link from "next/link";
import { notFound } from "next/navigation";
import { Suspense } from "react";
import { Card, PageHeader } from "@/components/page-header";
import { RequestsTable } from "@/components/requests-table";
import { RevokeButton } from "@/components/revoke-button";
import { Meter, RangePicker, Skeleton, StatTile, Status } from "@/components/ui";
import { UsageCharts } from "@/components/usage-charts";
import { requestTime } from "@/lib/clock";
import { count, date, percent, usd } from "@/lib/format";
import { gateway, GatewayError } from "@/lib/gateway";
import { rangeKey, RANGES, timeWindow, type SearchParams } from "@/lib/range";

export const metadata: Metadata = { title: "API key" };

export default function KeyPage({ params, searchParams }: PageProps<"/keys/[id]">) {
  return (
    <Suspense fallback={<Skeleton className="h-96" />}>
      <KeyDetail params={params} searchParams={searchParams} />
    </Suspense>
  );
}

async function KeyDetail({ params, searchParams }: { params: Promise<{ id: string }>; searchParams: Promise<SearchParams> }) {
  const [{ id }, sp] = await Promise.all([params, searchParams]);
  const range = rangeKey(sp);
  const w = timeWindow(range, await requestTime());
  let key;
  try {
    key = await gateway.key(id);
  } catch (e) {
    if (e instanceof GatewayError && e.status === 404) notFound();
    throw e;
  }
  const [month, series, recent] = await Promise.all([
    gateway.keyUsage(id),
    gateway.series({ ...w, key_id: id }),
    gateway.requests({ ...w, key_id: id }, undefined, 10),
  ]);
  const budget = key.monthly_budget_usd;

  return (
    <>
      <p className="mb-2 text-ink-2">
        <Link href="/keys" className="hover:text-ink">
          ← API keys
        </Link>
      </p>
      <PageHeader title={key.name} description={`${key.prefix}… · created ${date(key.created_at)}`}>
        {key.revoked_at ? <Status tone="neutral">Revoked {date(key.revoked_at)}</Status> : <RevokeButton id={key.id} name={key.name} />}
      </PageHeader>
      <div className="space-y-4">
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <div className="rounded-xl border border-line bg-surface px-4 py-3">
            <p className="text-ink-2">Spend this month</p>
            <p className="mt-1 text-2xl font-semibold tracking-tight">{usd(month.cost_usd)}</p>
            {budget != null ? (
              <div className="mt-2 space-y-1">
                <Meter value={month.cost_usd} max={budget} label="Monthly budget used" />
                <p className="text-xs text-ink-2">
                  {percent(month.cost_usd, budget)} of {usd(budget)} budget
                </p>
              </div>
            ) : (
              <p className="mt-0.5 text-xs text-ink-2">No budget</p>
            )}
          </div>
          <StatTile label="Requests this month" value={count(month.requests)} note={`${count(month.prompt_tokens + month.completion_tokens)} tokens`} />
          <StatTile label="Saved by cache" value={usd(month.saved_usd)} note={`${count(month.cache_hits)} cached answers`} />
          <StatTile
            label="Limits"
            value={key.rpm_limit ? `${count(key.rpm_limit)}/min` : "No rate limit"}
            note={key.allowed_models.length ? `Models: ${key.allowed_models.join(", ")}` : "All models"}
          />
        </div>
        <div className="flex items-center justify-between">
          <h2 className="font-medium">{RANGES[range].label}</h2>
          <RangePicker path={`/keys/${encodeURIComponent(id)}`} sp={sp} current={range} />
        </div>
        <UsageCharts series={series} />
        <Card
          title="Latest requests"
          action={
            <Link href={`/requests?key=${encodeURIComponent(id)}${range === "24h" ? "" : `&range=${range}`}`} className="text-ink-2 hover:text-ink">
              All requests →
            </Link>
          }
        >
          {recent.data.length ? <RequestsTable rows={recent.data} keyNames={new Map()} showKey={false} /> : <p className="text-ink-2">No requests in this range.</p>}
        </Card>
      </div>
    </>
  );
}
