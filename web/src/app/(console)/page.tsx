import type { Metadata } from "next";
import { Suspense } from "react";
import { BreakdownTable } from "@/components/breakdown-table";
import { Card, PageHeader } from "@/components/page-header";
import { RangePicker, Skeleton, StatTile } from "@/components/ui";
import { UsageCharts } from "@/components/usage-charts";
import { count, duration, percent, usd } from "@/lib/format";
import { requestTime } from "@/lib/clock";
import { gateway } from "@/lib/gateway";
import { rangeKey, RANGES, timeWindow, type SearchParams } from "@/lib/range";

export const metadata: Metadata = { title: "Overview" };

export default function OverviewPage({ searchParams }: PageProps<"/">) {
  return (
    <Suspense fallback={<OverviewSkeleton />}>
      <Overview searchParams={searchParams} />
    </Suspense>
  );
}

async function Overview({ searchParams }: { searchParams: Promise<SearchParams> }) {
  const sp = await searchParams;
  const range = rangeKey(sp);
  const w = timeWindow(range, await requestTime());
  const [totals, series, byModel, byProvider, byKey, keys] = await Promise.all([
    gateway.summary(w),
    gateway.series(w),
    gateway.breakdown(w, "model"),
    gateway.breakdown(w, "provider"),
    gateway.breakdown(w, "key"),
    gateway.keys(),
  ]);
  const keyName = new Map(keys.map((k) => [k.id, k.name]));
  const upstream = totals.requests - totals.cache_hits;

  return (
    <>
      <PageHeader title="Overview" description={`${RANGES[range].label}, all keys`}>
        <RangePicker path="/" sp={sp} current={range} />
      </PageHeader>
      <div className="space-y-4">
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-5">
          <StatTile label="Requests" value={count(totals.requests)} note={`${count(upstream)} sent to providers`} />
          <StatTile label="Spend" value={usd(totals.cost_usd)} note={`${count(totals.prompt_tokens + totals.completion_tokens)} tokens`} />
          <StatTile
            label="Saved by cache"
            value={usd(totals.saved_usd)}
            note={`${percent(totals.cache_hits, totals.requests)} of requests served from cache`}
          />
          <StatTile label="Error rate" value={percent(totals.errors, totals.requests)} note={`${count(totals.errors)} failed`} />
          <StatTile
            label="Upstream p95"
            value={upstream ? duration(totals.latency_p95_ms) : "–"}
            note={upstream ? `median ${duration(totals.latency_p50_ms)}` : "no provider calls"}
          />
        </div>
        <UsageCharts series={series} />
        <div className="grid gap-4 xl:grid-cols-3">
          <Card title="By model">
            <BreakdownTable
              name="Model"
              empty="No requests in this range."
              rows={byModel.groups.map((g) => ({ ...g, label: g.key, href: `/requests?model=${encodeURIComponent(g.key)}` }))}
            />
          </Card>
          <Card title="By provider">
            <BreakdownTable
              name="Provider"
              empty="No requests in this range."
              rows={byProvider.groups.map((g) => ({ ...g, label: g.key || "Not routed", href: g.key ? `/requests?provider=${encodeURIComponent(g.key)}` : undefined }))}
            />
          </Card>
          <Card title="Top keys">
            <BreakdownTable
              name="Key"
              empty="No requests in this range."
              rows={byKey.groups.slice(0, 8).map((g) => ({
                ...g,
                label: g.key ? (keyName.get(g.key) ?? g.key) : "No key (auth off)",
                href: g.key ? `/keys/${encodeURIComponent(g.key)}` : undefined,
              }))}
            />
          </Card>
        </div>
      </div>
    </>
  );
}

function OverviewSkeleton() {
  return (
    <div className="space-y-4">
      <Skeleton className="h-10 w-64" />
      <div className="grid grid-cols-2 gap-4 lg:grid-cols-5">
        {Array.from({ length: 5 }, (_, i) => (
          <Skeleton key={i} className="h-24" />
        ))}
      </div>
      <Skeleton className="h-72" />
    </div>
  );
}
