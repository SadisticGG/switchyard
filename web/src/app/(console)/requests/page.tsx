import type { Metadata } from "next";
import Link from "next/link";
import { Suspense } from "react";
import { PageHeader } from "@/components/page-header";
import { RequestsTable } from "@/components/requests-table";
import { Empty, FilterChips, RangePicker, Skeleton } from "@/components/ui";
import { requestTime } from "@/lib/clock";
import { gateway } from "@/lib/gateway";
import { filters, param, rangeKey, RANGES, timeWindow, withParams, type SearchParams } from "@/lib/range";

export const metadata: Metadata = { title: "Requests" };

export default function RequestsPage({ searchParams }: PageProps<"/requests">) {
  return (
    <Suspense fallback={<Skeleton className="h-96" />}>
      <Requests searchParams={searchParams} />
    </Suspense>
  );
}

async function Requests({ searchParams }: { searchParams: Promise<SearchParams> }) {
  const sp = await searchParams;
  const range = rangeKey(sp);
  const f = filters(sp);
  const beforeParam = Number(param(sp, "before"));
  const before = Number.isInteger(beforeParam) && beforeParam > 0 ? beforeParam : undefined;
  const w = timeWindow(range, await requestTime());
  const [page, keys, routing] = await Promise.all([gateway.requests({ ...w, ...f }, before), gateway.keys(), gateway.routing()]);
  const keyNames = new Map(keys.map((k) => [k.id, k.name]));

  const active = [
    f.key_id && { name: "key", label: `Key: ${keyNames.get(f.key_id) ?? f.key_id}` },
    f.model && { name: "model", label: `Model: ${f.model}` },
    f.provider && { name: "provider", label: `Provider: ${f.provider}` },
  ].filter(Boolean) as { name: string; label: string }[];

  return (
    <>
      <PageHeader title="Requests" description={`${RANGES[range].label}, newest first. Every request the gateway answered, cache hits included.`}>
        <RangePicker path="/requests" sp={sp} current={range} />
      </PageHeader>
      <div className="mb-4 flex flex-wrap items-center gap-x-6 gap-y-3">
        <FilterChips label="Status" path="/requests" sp={sp} name="status" options={[{ label: "All" }, { value: "error", label: "Errors" }]} />
        <FilterChips
          label="Served by"
          path="/requests"
          sp={sp}
          name="cache"
          options={[{ label: "All" }, { value: "miss", label: "Providers" }, { value: "hit", label: "Cache" }]}
        />
        <FilterChips
          label="Model"
          path="/requests"
          sp={sp}
          name="model"
          options={[{ label: "All" }, ...routing.models.map((m) => ({ value: m.name, label: m.name }))]}
        />
        {active
          .filter((a) => a.name !== "model")
          .map((a) => (
            <Link key={a.name} href={withParams("/requests", sp, { [a.name]: undefined, before: undefined })} className="rounded-full border border-line px-2.5 py-0.5 text-xs hover:bg-surface-2">
              {a.label} <span aria-label="Remove filter">✕</span>
            </Link>
          ))}
      </div>
      {page.data.length === 0 ? (
        <Empty title="No requests match">Try a longer time range or fewer filters.</Empty>
      ) : (
        <>
          <RequestsTable rows={page.data} keyNames={keyNames} />
          <div className="mt-3 flex justify-between text-ink-2">
            {before ? (
              <Link href={withParams("/requests", sp, { before: undefined })} className="hover:text-ink">
                ← Newest
              </Link>
            ) : (
              <span />
            )}
            {page.next_before && (
              <Link href={withParams("/requests", sp, { before: String(page.next_before) })} className="hover:text-ink">
                Older →
              </Link>
            )}
          </div>
        </>
      )}
    </>
  );
}
