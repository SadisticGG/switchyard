import Link from "next/link";
import { count, duration, time, usd } from "@/lib/format";
import type { RequestRecord } from "@/lib/types";
import { Status } from "./ui";

function outcome(r: RequestRecord) {
  if (r.status >= 500) return <Status tone="critical">{r.status}</Status>;
  if (r.status >= 400) return <Status tone="warning">{r.status}</Status>;
  return <Status tone="good">{r.status}</Status>;
}

/** The request log. Each row is one usage event, newest first. */
export function RequestsTable({ rows, keyNames, showKey = true }: { rows: RequestRecord[]; keyNames: Map<string, string>; showKey?: boolean }) {
  return (
    <div className="overflow-x-auto rounded-xl border border-line bg-surface">
      <table className="tnum w-full min-w-[56rem] text-left whitespace-nowrap">
        <thead className="text-xs text-ink-2">
          <tr className="border-b border-line">
            <th className="px-4 py-2 font-medium">Time, UTC</th>
            {showKey && <th className="px-4 py-2 font-medium">Key</th>}
            <th className="px-4 py-2 font-medium">Model</th>
            <th className="px-4 py-2 font-medium">Served by</th>
            <th className="px-4 py-2 font-medium">Status</th>
            <th className="px-4 py-2 text-right font-medium">Tokens in / out</th>
            <th className="px-4 py-2 text-right font-medium">Cost</th>
            <th className="px-4 py-2 text-right font-medium">Latency</th>
            <th className="px-4 py-2 font-medium">Request ID</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.id} className="border-b border-line last:border-0">
              <td className="px-4 py-2 whitespace-nowrap text-ink-2" title={r.created_at}>
                {time(r.created_at, true)}
              </td>
              {showKey && (
                <td className="max-w-36 truncate px-4 py-2">
                  {r.key_id ? (
                    <Link href={`/keys/${encodeURIComponent(r.key_id)}`} className="hover:underline">
                      {keyNames.get(r.key_id) ?? r.key_id}
                    </Link>
                  ) : (
                    <span className="text-ink-2">–</span>
                  )}
                </td>
              )}
              <td className="px-4 py-2 font-mono text-xs">{r.model}</td>
              <td className="px-4 py-2">
                {r.cache ? (
                  <span>
                    Cache <span className="text-ink-2">· {r.cache}</span>
                  </span>
                ) : r.provider ? (
                  <span>
                    {r.provider} <span className="font-mono text-xs text-ink-2">{r.upstream_model}</span>
                  </span>
                ) : (
                  <span className="text-ink-2">Not routed</span>
                )}
                {r.streamed && <span className="ml-1.5 rounded bg-surface-2 px-1 text-[11px] text-ink-2">stream</span>}
              </td>
              <td className="px-4 py-2">{outcome(r)}</td>
              <td className="px-4 py-2 text-right text-ink-2">
                {count(r.prompt_tokens)} / {count(r.completion_tokens)}
              </td>
              <td className="px-4 py-2 text-right">
                {r.cache ? <span title={`Would have cost ${usd(r.saved_usd)}`}>$0 <span className="text-good-ink">−{usd(r.saved_usd)}</span></span> : usd(r.cost_usd)}
              </td>
              <td className="px-4 py-2 text-right">{duration(r.latency_ms)}</td>
              <td className="max-w-40 truncate px-4 py-2 font-mono text-xs text-ink-2" title={r.request_id}>
                {r.request_id}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
