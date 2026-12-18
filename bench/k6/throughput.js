// One target at one arrival rate, reported as a single line: the driver
// (bench/run.sh throughput) raises the rate until the target falls behind.
//   k6 run -e TARGET=full -e RATE=3000 /k6/throughput.js
import { check } from "k6";
import { chat, createKey, TREND_STATS } from "./lib.js";

const TARGET = __ENV.TARGET || "proxy";
const RATE = Number(__ENV.RATE || 1000);
const DURATION = Number(__ENV.DURATION || 30);

export const options = {
  scenarios: {
    warmup: { executor: "constant-arrival-rate", exec: "run", rate: RATE, timeUnit: "1s", duration: "10s", preAllocatedVUs: Math.max(200, Math.ceil(RATE * 0.15)), maxVUs: 4000, tags: { phase: "warmup" } },
    measure: { executor: "constant-arrival-rate", exec: "run", rate: RATE, timeUnit: "1s", duration: `${DURATION}s`, startTime: "10s", preAllocatedVUs: Math.max(200, Math.ceil(RATE * 0.15)), maxVUs: 4000, tags: { phase: "measure" } },
  },
  thresholds: {
    "http_req_duration{phase:measure}": ["max>=0"],
    "http_req_failed{phase:measure}": ["rate>=0"],
    "http_reqs{phase:measure}": ["count>=0"],
    "dropped_iterations{scenario:measure}": ["count>=0"],
  },
  summaryTrendStats: TREND_STATS,
  discardResponseBodies: true,
};

export function setup() {
  return { key: TARGET === "full" ? createKey() : "" };
}

export function run({ key }) {
  const res = chat(TARGET, key, false);
  check(res, { "status 200": (r) => r.status === 200 });
}

export function handleSummary(data) {
  const d = data.metrics["http_req_duration{phase:measure}"].values;
  const served = data.metrics["http_reqs{phase:measure}"].values.count;
  const dropped = data.metrics["dropped_iterations{scenario:measure}"]?.values.count ?? 0;
  const failed = data.metrics["http_req_failed{phase:measure}"].values.rate;
  const row = {
    target: TARGET,
    offered_rps: RATE,
    served_rps: Math.round(served / DURATION),
    failed_pct: +(failed * 100).toFixed(3),
    dropped,
    p50_ms: +d.med.toFixed(2),
    p99_ms: +d["p(99)"].toFixed(2),
  };
  const line = JSON.stringify(row);
  return { stdout: line + "\n", [`/results/throughput-${TARGET}-${RATE}.json`]: line + "\n" };
}
