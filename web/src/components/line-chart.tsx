"use client";

import { useId, useLayoutEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from "react";
import { FORMATS, niceTicks, tickFormat, type ChartFormat } from "@/lib/axis";
import { time } from "@/lib/format";

export type ChartSeries = {
  name: string;
  /** A CSS colour, normally one of the --series-N tokens, in slot order. */
  color: string;
  values: number[];
};

const HEIGHT = 180;
const PAD = { top: 8, right: 12, bottom: 22, left: 48 };

/**
 * A time-series line chart: one 2px line per series on hairline gridlines,
 * a crosshair readout of every series at the hovered or focused bucket, and
 * the same numbers in a table view.
 */
export function LineChart({
  times,
  stepSeconds,
  series,
  format,
  label,
}: {
  times: string[];
  stepSeconds: number;
  series: ChartSeries[];
  format: ChartFormat;
  /** What the chart shows, for assistive technology. */
  label: string;
}) {
  const fmt = FORMATS[format];
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(640);
  const [active, setActive] = useState<number | null>(null);
  const tableId = useId();

  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(([e]) => setWidth(Math.max(240, Math.round(e.contentRect.width))));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const n = times.length;
  const ticks = niceTicks(Math.max(0, ...series.flatMap((s) => s.values)));
  const top = ticks[ticks.length - 1];
  const tick = tickFormat(format, ticks);
  const plotW = width - PAD.left - PAD.right;
  const plotH = HEIGHT - PAD.top - PAD.bottom;
  const x = (i: number) => PAD.left + (n <= 1 ? plotW / 2 : (i / (n - 1)) * plotW);
  const y = (v: number) => PAD.top + plotH - (v / top) * plotH;
  const multiDay = stepSeconds >= 3600 * 3 || (n > 1 && Date.parse(times[n - 1]) - Date.parse(times[0]) > 86_400_000);
  const labelEvery = Math.max(1, Math.ceil(n / Math.max(2, Math.floor(plotW / 90))));

  const pick = (e: PointerEvent<SVGRectElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    const i = Math.round(((e.clientX - r.left) / r.width) * (n - 1));
    setActive(Math.min(n - 1, Math.max(0, i)));
  };
  const keys = (e: KeyboardEvent<SVGRectElement>) => {
    const moves: Record<string, number> = { ArrowLeft: -1, ArrowRight: 1, Home: -n, End: n };
    if (!(e.key in moves)) return;
    e.preventDefault();
    setActive((a) => Math.min(n - 1, Math.max(0, (a ?? n - 1) + moves[e.key])));
  };

  const tipLeft = active === null ? 0 : x(active);
  const tipOnLeft = active !== null && tipLeft > width * 0.6;

  return (
    <figure className="space-y-2">
      {series.length > 1 && (
        <ul className="flex flex-wrap gap-x-4 gap-y-1 text-ink-2" aria-label="Legend">
          {series.map((s) => (
            <li key={s.name} className="flex items-center gap-1.5">
              <span className="h-0.5 w-3 rounded-full" style={{ background: s.color }} aria-hidden />
              {s.name}
            </li>
          ))}
        </ul>
      )}
      <div ref={box} className="relative">
        <svg width={width} height={HEIGHT} role="img" aria-label={label} aria-describedby={tableId} className="block overflow-visible">
          {ticks.map((t) => (
            <g key={t}>
              <line x1={PAD.left} x2={width - PAD.right} y1={y(t)} y2={y(t)} stroke={t === 0 ? "var(--axis)" : "var(--line)"} strokeWidth={1} />
              <text x={PAD.left - 8} y={y(t)} dy="0.32em" textAnchor="end" className="tnum fill-ink-2 text-[11px]">
                {tick(t)}
              </text>
            </g>
          ))}
          {times.map((t, i) =>
            i % labelEvery === 0 ? (
              <text key={t} x={x(i)} y={HEIGHT - 6} textAnchor={i === 0 ? "start" : "middle"} className="tnum fill-ink-2 text-[11px]">
                {time(t, multiDay)}
              </text>
            ) : null,
          )}
          {series.map((s) => (
            <polyline
              key={s.name}
              points={s.values.map((v, i) => `${x(i)},${y(v)}`).join(" ")}
              fill="none"
              stroke={s.color}
              strokeWidth={2}
              strokeLinejoin="round"
              strokeLinecap="round"
            />
          ))}
          {active !== null && (
            <g pointerEvents="none">
              <line x1={x(active)} x2={x(active)} y1={PAD.top} y2={PAD.top + plotH} stroke="var(--axis)" strokeWidth={1} />
              {series.map((s) => (
                <circle key={s.name} cx={x(active)} cy={y(s.values[active])} r={4} fill={s.color} stroke="var(--surface)" strokeWidth={2} />
              ))}
            </g>
          )}
          <rect
            x={PAD.left}
            y={PAD.top}
            width={plotW}
            height={plotH}
            fill="transparent"
            tabIndex={0}
            aria-label={`${label}: use the arrow keys to read values`}
            onPointerMove={pick}
            onPointerLeave={() => setActive(null)}
            onFocus={() => setActive((a) => a ?? n - 1)}
            onBlur={() => setActive(null)}
            onKeyDown={keys}
            className="outline-none"
          />
        </svg>
        {active !== null && (
          <div
            role="status"
            className="pointer-events-none absolute top-1 z-10 min-w-36 rounded-lg border border-line bg-surface px-3 py-2 shadow-lg"
            style={tipOnLeft ? { right: width - tipLeft + 12 } : { left: tipLeft + 12 }}
          >
            <p className="mb-1 text-xs text-ink-2">{time(times[active], true)} UTC</p>
            {series.map((s) => (
              <p key={s.name} className="flex items-center gap-2">
                <span className="h-0.5 w-3 shrink-0 rounded-full" style={{ background: s.color }} aria-hidden />
                <span className="tnum font-semibold">{fmt(s.values[active])}</span>
                <span className="text-ink-2">{s.name}</span>
              </p>
            ))}
          </div>
        )}
      </div>
      <details className="text-ink-2">
        <summary className="cursor-pointer select-none text-xs hover:text-ink">Show as table</summary>
        <div className="mt-2 max-h-64 overflow-auto">
          <table id={tableId} className="tnum w-full text-left text-xs">
            <caption className="sr-only">{label}</caption>
            <thead>
              <tr className="border-b border-line">
                <th className="py-1 pr-4 font-medium">Time, UTC</th>
                {series.map((s) => (
                  <th key={s.name} className="py-1 pr-4 text-right font-medium">
                    {s.name}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {times.map((t, i) => (
                <tr key={t} className="border-b border-line/60">
                  <td className="py-1 pr-4">{time(t, true)}</td>
                  {series.map((s) => (
                    <td key={s.name} className="py-1 pr-4 text-right text-ink">
                      {fmt(s.values[i])}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </figure>
  );
}
