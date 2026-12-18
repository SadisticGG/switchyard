import { compact, count, duration, usd } from "./format";

export const FORMATS = { count, usd, ms: duration } as const;
export type ChartFormat = keyof typeof FORMATS;


/**
 * Tick labels in one style per axis: compact once the axis reaches 10K,
 * and only as many decimals as the tick step needs.
 */
export function tickFormat(format: ChartFormat, ticks: number[]): (v: number) => string {
  const top = ticks[ticks.length - 1];
  const step = ticks[1] - ticks[0];
  const decimals = (unit: number) => Math.max(0, -Math.floor(Math.log10(step / unit) + 1e-9));
  const num = (v: number, d: number) => v.toLocaleString("en-US", { minimumFractionDigits: d, maximumFractionDigits: d });
  switch (format) {
    case "count":
      return (v) => (top >= 10_000 ? compact.format(v) : num(v, decimals(1)));
    case "usd":
      return (v) => (top >= 10_000 ? "$" + compact.format(v) : "$" + num(v, decimals(1)));
    case "ms":
      return (v) => (v === 0 ? "0" : top >= 1000 ? `${num(v / 1000, decimals(1000))} s` : `${num(v, decimals(1))} ms`);
  }
}

/** Rounds max up to 1, 2 or 5 × 10ⁿ and returns ~4 evenly spaced ticks. */
export function niceTicks(max: number): number[] {
  if (max <= 0) return [0, 1];
  const raw = max / 4;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 5, 10].map((m) => m * mag).find((s) => s >= raw)!;
  const ticks = [];
  for (let v = 0; v < max + step * 0.999; v += step) ticks.push(Number(v.toPrecision(12)));
  return ticks;
}

