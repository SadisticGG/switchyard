import Link from "next/link";
import { count, duration, percent, usd } from "@/lib/format";
import type { Totals } from "@/lib/types";
import { ShareBar } from "./ui";

export type BreakdownRow = Totals & { key: string; label: string; href?: string };

/** Rows ranked by spend, each with a bar for its share of the largest. */
export function BreakdownTable({ rows, name, empty }: { rows: BreakdownRow[]; name: string; empty: string }) {
  if (rows.length === 0) return <p className="text-ink-2">{empty}</p>;
  const top = Math.max(...rows.map((r) => r.cost_usd));
  return (
    <table className="tnum w-full text-left">
      <thead className="text-xs text-ink-2">
        <tr>
          <th className="pb-2 font-medium">{name}</th>
          <th className="pb-2 text-right font-medium">Requests</th>
          <th className="w-2/5 pb-2 pl-4 font-medium">Spend</th>
          <th className="pb-2 text-right font-medium">p95</th>
          <th className="pb-2 text-right font-medium">Errors</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr key={r.key} className="border-t border-line">
            <td className="max-w-40 truncate py-2 pr-3">
              {r.href ? (
                <Link href={r.href} className="hover:underline">
                  {r.label}
                </Link>
              ) : (
                r.label
              )}
            </td>
            <td className="py-2 text-right">{count(r.requests)}</td>
            <td className="py-2 pl-4">
              <div className="flex items-center gap-2">
                <div className="flex-1">
                  <ShareBar value={r.cost_usd} max={top} />
                </div>
                <span className="w-16 text-right">{usd(r.cost_usd)}</span>
              </div>
            </td>
            <td className="py-2 text-right text-ink-2">{r.latency_p95_ms ? duration(r.latency_p95_ms) : "–"}</td>
            <td className="py-2 text-right text-ink-2">{r.errors ? percent(r.errors, r.requests) : "0"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
