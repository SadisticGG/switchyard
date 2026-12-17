import { describe, expect, it } from "vitest";
import { ago, count, duration, percent, usd } from "./format";
import { filters, rangeKey, timeWindow, withParams } from "./range";

describe("format", () => {
  it("counts in full below 10K and compact above", () => {
    expect(count(1284)).toBe("1,284");
    expect(count(12_900)).toBe("12.9K");
  });
  it("gives small amounts of money enough decimals", () => {
    expect(usd(0)).toBe("$0");
    expect(usd(0.0042)).toBe("$0.0042");
    expect(usd(0.25)).toBe("$0.25");
    expect(usd(3.1)).toBe("$3.10");
    expect(usd(93.4512)).toBe("$93.45");
    expect(usd(12_345)).toBe("$12.3K");
  });
  it("formats durations and shares", () => {
    expect(duration(950)).toBe("950 ms");
    expect(duration(1400)).toBe("1.4 s");
    expect(duration(125_000)).toBe("2 min");
    expect(percent(871, 1000)).toBe("87%");
    expect(percent(5, 1000)).toBe("0.5%");
    expect(percent(1, 0)).toBe("–");
  });
  it("says how long ago", () => {
    const now = Date.parse("2027-01-10T12:00:00Z");
    expect(ago("2027-01-10T11:59:50Z", now)).toBe("just now");
    expect(ago("2027-01-10T11:55:00Z", now)).toBe("5 min ago");
    expect(ago("2027-01-08T12:00:00Z", now)).toBe("2 d ago");
  });
});

describe("range", () => {
  it("falls back to the default range", () => {
    expect(rangeKey({ range: "7d" })).toBe("7d");
    expect(rangeKey({ range: "1y" })).toBe("24h");
    expect(rangeKey({})).toBe("24h");
  });
  it("computes a window ending now", () => {
    const w = timeWindow("1h", Date.parse("2027-01-10T12:00:00Z"));
    expect(w).toEqual({ since: "2027-01-10T11:00:00.000Z", until: "2027-01-10T12:00:00.000Z" });
  });
  it("keeps only known filter values", () => {
    expect(filters({ key: "key_1", cache: "maybe", status: "error", model: "" })).toEqual({
      key_id: "key_1",
      model: undefined,
      provider: undefined,
      cache: undefined,
      status: "error",
    });
  });
  it("patches search params into links", () => {
    expect(withParams("/requests", { range: "7d", model: "demo" }, { model: undefined, status: "error" })).toBe(
      "/requests?range=7d&status=error",
    );
  });
});

import { niceTicks, tickFormat } from "./axis";

describe("chart axis", () => {
  it("picks round ticks", () => {
    expect(niceTicks(17_000)).toEqual([0, 5000, 10_000, 15_000, 20_000]);
    expect(niceTicks(0.37)).toEqual([0, 0.1, 0.2, 0.3, 0.4]);
    expect(niceTicks(0)).toEqual([0, 1]);
  });
  it("labels an axis in one style", () => {
    const counts = niceTicks(17_000);
    expect(counts.map(tickFormat("count", counts))).toEqual(["0", "5K", "10K", "15K", "20K"]);
    const dollars = niceTicks(600);
    expect(dollars.map(tickFormat("usd", dollars))).toEqual(["$0", "$200", "$400", "$600"]);
    const cents = niceTicks(0.37);
    expect(cents.map(tickFormat("usd", cents))).toEqual(["$0.0", "$0.1", "$0.2", "$0.3", "$0.4"]);
    const ms = niceTicks(2900);
    expect(ms.map(tickFormat("ms", ms))).toEqual(["0", "1 s", "2 s", "3 s"]);
  });
});

describe("time", () => {
  it("is always UTC", async () => {
    const { time } = await import("./format");
    expect(time("2027-01-10T23:30:00Z")).toBe("23:30");
    expect(time("2027-01-10T23:30:00Z", true)).toBe("Jan 10 23:30");
  });
});
