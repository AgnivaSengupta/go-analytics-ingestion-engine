import http from "k6/http";
import { check } from "k6";
import { Counter } from "k6/metrics";
import { benchmarkConfig, buildPayload, buildSummary } from "./config.js";

const cfg = benchmarkConfig();
const scenario = __ENV.SCENARIO || "steady";
const accepted = new Counter("accepted_events");

export const options = {
  scenarios: {
    smoke: {
      executor: "constant-vus",
      vus: 5,
      duration: "10s",
      gracefulStop: "5s",
    },
    // RATE requests/s; events/s = RATE * BATCH_SIZE (default 1000 * 10 = 10k).
    target: {
      executor: "constant-arrival-rate",
      rate: Number(__ENV.RATE || 1000),
      timeUnit: "1s",
      duration: __ENV.DURATION || "60s",
      preAllocatedVUs: 200,
      maxVUs: 5000,
    },
    steady: {
      executor: "constant-arrival-rate",
      rate: 300,
      timeUnit: "1s",
      duration: "30s",
      preAllocatedVUs: 100,
      maxVUs: 500,
    },
    step: {
      executor: "ramping-arrival-rate",
      startRate: 100,
      timeUnit: "1s",
      preAllocatedVUs: 150,
      maxVUs: 1500,
      stages: [
        { target: 300, duration: "10s" },
        { target: 600, duration: "15s" },
        { target: 1000, duration: "15s" },
        { target: 1500, duration: "20s" },
        { target: 0, duration: "10s" },
      ],
    },
    spike: {
      executor: "ramping-arrival-rate",
      startRate: 200,
      timeUnit: "1s",
      preAllocatedVUs: 200,
      maxVUs: 2500,
      stages: [
        { target: 500, duration: "10s" },
        { target: 1800, duration: "25s" },
        { target: 200, duration: "10s" },
      ],
    },
    scaling: {
      executor: "ramping-arrival-rate",
      startRate: 100,
      timeUnit: "1s",
      preAllocatedVUs: 100,
      maxVUs: 1000,
      stages: [
        { target: 300, duration: "1m" },
        { target: 300, duration: "3m" },
        { target: 0, duration: "30s" },
      ],
    },
  },
  summaryTrendStats: ["avg", "min", "med", "max", "p(90)", "p(95)", "p(99)"],
};

// Filter active scenario
if (options.scenarios[scenario]) {
  options.scenarios = { [scenario]: options.scenarios[scenario] };
}

export default function () {
  const payload = buildPayload(cfg.batchSize, cfg.blogCount);
  const res = http.post(`${cfg.baseUrl}/v1/ingest`, payload, {
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${cfg.apiKey}`,
    },
  });

  if (res.status === 202) accepted.add(res.json("accepted_events"));
  check(res, {
    "status is 202 or 503": (r) => r.status === 202 || r.status === 503,
  });
}

export function handleSummary(data) {
  const summary = buildSummary(data, {
    base_url: cfg.baseUrl,
    scenario: scenario,
    batch_size: cfg.batchSize,
  });

  const acceptedTotal = data.metrics.accepted_events ? data.metrics.accepted_events.values.count : 0;
  return { stdout: `${summary}\naccepted_events: ${acceptedTotal}\n` };
}
