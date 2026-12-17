// Shared pieces of the benchmark scripts.
import http from "k6/http";

export const TARGETS = {
  direct: "http://upstream:9000/v1",
  proxy: "http://gw-proxy:8080/v1",
  full: "http://gw-full:8080/v1",
};

export const TREND_STATS = ["avg", "min", "med", "p(90)", "p(95)", "p(99)", "max"];

/** Creates an API key on the full gateway; the other targets need none. */
export function createKey() {
  const res = http.post(
    "http://gw-full:8080/admin/keys",
    JSON.stringify({ name: `bench-${Date.now()}`, rpm_limit: 10_000_000 }),
    { headers: { Authorization: `Bearer ${__ENV.ADMIN_TOKEN}`, "Content-Type": "application/json" }, responseType: "text" },
  );
  if (res.status !== 201) throw new Error(`create key: ${res.status} ${res.body}`);
  return res.json("secret");
}

/** One chat completion with a prompt no earlier request used. */
export function chat(target, key, stream, tags) {
  const headers = { "Content-Type": "application/json" };
  if (target === "full") headers.Authorization = `Bearer ${key}`;
  const body = JSON.stringify({
    model: target === "direct" ? "bench-model" : "bench",
    stream,
    messages: [{ role: "user", content: `Benchmark request ${__VU}-${__ITER}-${Math.random()}: explain the gateway in one line.` }],
  });
  return http.post(`${TARGETS[target]}/chat/completions`, body, { headers, tags: { target, ...tags } });
}

/**
 * Runs each target in turn at a constant arrival rate, each after a warm-up
 * whose samples are tagged phase=warmup and left out of the results.
 */
export function sequentialScenarios(exec, { rate, warmup, duration, gap = 5 }) {
  const scenarios = {};
  let start = 0;
  for (const target of Object.keys(TARGETS)) {
    for (const [phase, secs] of [["warmup", warmup], ["measure", duration]]) {
      scenarios[`${target}_${phase}`] = {
        executor: "constant-arrival-rate",
        exec,
        rate,
        timeUnit: "1s",
        duration: `${secs}s`,
        startTime: `${start}s`,
        preAllocatedVUs: Math.max(50, Math.ceil(rate * 0.2)),
        maxVUs: Math.max(200, rate),
        env: { TARGET: target },
        tags: { target, phase },
      };
      start += secs;
    }
    start += gap;
  }
  return scenarios;
}

/** Thresholds that make k6 report per-target numbers (and fail on errors). */
export function perTargetThresholds(metrics) {
  const t = {};
  for (const target of Object.keys(TARGETS)) {
    for (const m of metrics) t[`${m}{target:${target},phase:measure}`] = m === "http_req_failed" ? ["rate<0.001"] : ["max>=0"];
  }
  return t;
}

/** A compact table of the measured phase, plus the full JSON for the record. */
export function summarize(data, name, metrics) {
  const rows = [];
  for (const target of Object.keys(TARGETS)) {
    for (const m of metrics) {
      const v = data.metrics[`${m}{target:${target},phase:measure}`]?.values;
      if (!v) continue;
      if (m === "http_req_failed") rows.push(`${target.padEnd(7)} ${m.padEnd(18)} ${(v.rate * 100).toFixed(3)}% failed`);
      else rows.push(`${target.padEnd(7)} ${m.padEnd(18)} p50 ${v.med.toFixed(2)}  p90 ${v["p(90)"].toFixed(2)}  p99 ${v["p(99)"].toFixed(2)}  max ${v.max.toFixed(2)} ms`);
    }
  }
  const text = `${name}\n${rows.join("\n")}\n`;
  return { stdout: text, [`/results/${name}.json`]: JSON.stringify(data, null, 2), [`/results/${name}.txt`]: text };
}
