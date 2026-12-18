import Link from "next/link";
import type { ReactNode } from "react";
import { RANGES, withParams, type RangeKey, type SearchParams } from "@/lib/range";

/** A headline number with its label and an optional note under it. */
export function StatTile({ label, value, note }: { label: string; value: string; note?: ReactNode }) {
  return (
    <div className="rounded-xl border border-line bg-surface px-4 py-3">
      <p className="text-ink-2">{label}</p>
      <p className="mt-1 text-2xl font-semibold tracking-tight">{value}</p>
      {note && <p className="mt-0.5 text-xs text-ink-2">{note}</p>}
    </div>
  );
}

/** Preset time ranges as links, so the range is part of the URL. */
export function RangePicker({ path, sp, current }: { path: string; sp: SearchParams; current: RangeKey }) {
  return (
    <nav aria-label="Time range" className="flex rounded-lg border border-line bg-surface p-0.5">
      {(Object.keys(RANGES) as RangeKey[]).map((r) => (
        <Link
          key={r}
          href={withParams(path, sp, { range: r === "24h" ? undefined : r, before: undefined })}
          aria-current={r === current ? "true" : undefined}
          title={RANGES[r].label}
          className={`rounded-md px-2.5 py-1 text-xs ${r === current ? "bg-surface-2 font-semibold text-ink" : "text-ink-2 hover:text-ink"}`}
          scroll={false}
        >
          {r}
        </Link>
      ))}
    </nav>
  );
}

/** One choice of a filter: a link that sets or clears a search param. */
export function FilterChips({
  label,
  path,
  sp,
  name,
  options,
}: {
  label: string;
  path: string;
  sp: SearchParams;
  name: string;
  options: { value?: string; label: string }[];
}) {
  const current = typeof sp[name] === "string" ? sp[name] : undefined;
  return (
    <div className="flex items-center gap-2">
      <span className="text-ink-2">{label}</span>
      <div className="flex rounded-lg border border-line bg-surface p-0.5">
        {options.map((o) => (
          <Link
            key={o.label}
            href={withParams(path, sp, { [name]: o.value, before: undefined })}
            aria-current={current === o.value ? "true" : undefined}
            className={`rounded-md px-2.5 py-1 text-xs ${current === o.value ? "bg-surface-2 font-semibold text-ink" : "text-ink-2 hover:text-ink"}`}
            scroll={false}
          >
            {o.label}
          </Link>
        ))}
      </div>
    </div>
  );
}

type Tone = "good" | "warning" | "critical" | "neutral";

const TONES: Record<Tone, { icon: string; dot: string }> = {
  good: { icon: "✓", dot: "bg-good" },
  warning: { icon: "!", dot: "bg-warning" },
  critical: { icon: "✕", dot: "bg-critical" },
  neutral: { icon: "–", dot: "bg-axis" },
};

/** A state: always an icon and a word next to the colour, never colour alone. */
export function Status({ tone, children }: { tone: Tone; children: ReactNode }) {
  const t = TONES[tone];
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <span className={`grid size-4 place-items-center rounded-full text-[10px] font-bold text-[#0b0b0b] ${t.dot}`} aria-hidden>
        {t.icon}
      </span>
      {children}
    </span>
  );
}

/**
 * Spend against a budget. The fill turns warning past 80% and critical at
 * 100%; the track is a lighter step so the whole bar reads as one state.
 */
export function Meter({ value, max, label }: { value: number; max: number; label: string }) {
  const share = max > 0 ? Math.min(1, value / max) : 0;
  const fill = share >= 1 ? "bg-critical" : share >= 0.8 ? "bg-warning" : "bg-accent";
  return (
    <div
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max}
      aria-valuenow={value}
      className="h-1.5 w-full overflow-hidden rounded-full bg-surface-2"
    >
      <div className={`h-full rounded-full ${fill}`} style={{ width: `${share * 100}%` }} />
    </div>
  );
}

/** A thin horizontal bar for a share of the largest row, beside its number. */
export function ShareBar({ value, max }: { value: number; max: number }) {
  const w = max > 0 ? Math.max(value > 0 ? 2 : 0, (value / max) * 100) : 0;
  return (
    <div className="h-2 w-full" aria-hidden>
      <div className="h-full rounded-r-[4px] bg-series-1" style={{ width: `${w}%` }} />
    </div>
  );
}

export function Empty({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="rounded-xl border border-dashed border-line px-6 py-10 text-center">
      <p className="font-medium">{title}</p>
      {children && <div className="mt-1 text-ink-2">{children}</div>}
    </div>
  );
}

export function Skeleton({ className = "" }: { className?: string }) {
  return <div className={`animate-pulse rounded-xl bg-surface-2 ${className}`} aria-hidden />;
}
