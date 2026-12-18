// Streaming through the gateway: time to first byte (the first chunk is
// flushed as soon as the upstream sends it) and time to the end of the stream.
//   k6 run -e RATE=200 /k6/stream.js
import { check } from "k6";
import { chat, createKey, perTargetThresholds, sequentialScenarios, summarize, TREND_STATS } from "./lib.js";

const RATE = Number(__ENV.RATE || 200);
const METRICS = ["http_req_waiting", "http_req_duration", "http_req_failed"];

export const options = {
  scenarios: sequentialScenarios("run", { rate: RATE, warmup: Number(__ENV.WARMUP || 10), duration: Number(__ENV.DURATION || 45) }),
  thresholds: perTargetThresholds(METRICS),
  summaryTrendStats: TREND_STATS,
};

export function setup() {
  return { key: createKey() };
}

export function run({ key }) {
  const res = chat(__ENV.TARGET, key, true);
  check(res, { "status 200": (r) => r.status === 200, "stream finished": (r) => r.body && r.body.includes("[DONE]") });
}

export function handleSummary(data) {
  return summarize(data, `stream-${RATE}rps`, METRICS);
}
