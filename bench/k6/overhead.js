// Latency the gateway adds at a fixed request rate: the same requests sent
// to the upstream directly, through the bare proxy and through the full stack.
//   k6 run -e RATE=500 -e DURATION=60 /k6/overhead.js
import { check } from "k6";
import { chat, createKey, perTargetThresholds, sequentialScenarios, summarize, TREND_STATS } from "./lib.js";

const RATE = Number(__ENV.RATE || 500);
const METRICS = ["http_req_duration", "http_req_failed"];

export const options = {
  scenarios: sequentialScenarios("run", { rate: RATE, warmup: Number(__ENV.WARMUP || 15), duration: Number(__ENV.DURATION || 60) }),
  thresholds: perTargetThresholds(METRICS),
  summaryTrendStats: TREND_STATS,
  discardResponseBodies: true,
};

export function setup() {
  return { key: createKey() };
}

export function run({ key }) {
  const res = chat(__ENV.TARGET, key, false);
  check(res, { "status 200": (r) => r.status === 200 });
}

export function handleSummary(data) {
  return summarize(data, `overhead-${RATE}rps`, METRICS);
}
