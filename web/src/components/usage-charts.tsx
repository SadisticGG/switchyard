import type { Series } from "@/lib/types";
import { Card } from "./page-header";
import { LineChart } from "./line-chart";
import { Empty } from "./ui";

/** Requests, spend and latency over time for one slice of traffic. */
export function UsageCharts({ series }: { series: Series }) {
  const b = series.buckets;
  const times = b.map((x) => x.start);
  const step = series.step_seconds;
  const perStep = step >= 3600 ? `per ${step / 3600} h` : `per ${step / 60} min`;
  if (!b.some((x) => x.requests > 0)) {
    return <Empty title="No traffic in this range">Charts appear once requests come in. Try a longer range.</Empty>;
  }
  return (
    <div className="grid gap-4 xl:grid-cols-2">
      <Card title={`Requests, ${perStep}`} className="xl:col-span-2">
        <LineChart
          label="Requests over time"
          times={times}
          stepSeconds={step}
          format="count"
          series={[
            { name: "Served by providers", color: "var(--series-1)", values: b.map((x) => x.requests - x.cache_hits) },
            { name: "From cache", color: "var(--series-2)", values: b.map((x) => x.cache_hits) },
            { name: "Errors", color: "var(--series-3)", values: b.map((x) => x.errors) },
          ]}
        />
      </Card>
      <Card title={`Spend, ${perStep}`}>
        <LineChart
          label="Spend and spend avoided by the cache over time"
          times={times}
          stepSeconds={step}
          format="usd"
          series={[
            { name: "Spent", color: "var(--series-1)", values: b.map((x) => x.cost_usd) },
            { name: "Avoided by cache", color: "var(--series-2)", values: b.map((x) => x.saved_usd) },
          ]}
        />
      </Card>
      <Card title="Upstream latency">
        <LineChart
          label="Latency of requests served by providers, median and 95th percentile"
          times={times}
          stepSeconds={step}
          format="ms"
          series={[
            { name: "p50", color: "var(--series-1)", values: b.map((x) => x.latency_p50_ms) },
            { name: "p95", color: "var(--series-2)", values: b.map((x) => x.latency_p95_ms) },
          ]}
        />
      </Card>
    </div>
  );
}
