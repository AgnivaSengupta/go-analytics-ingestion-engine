import http from "k6/http";
import { check } from "k6";
import { benchmarkConfig, buildPayload, buildSummary } from "./config.js";

const cfg = benchmarkConfig();
const targetRps = Number(__ENV.TARGET_RPS || 200);
const duration = __ENV.DURATION || "20s";

export const options = {
  scenarios: {
    saturation_step: {
      executor: "constant-arrival-rate",
      rate: targetRps,
      timeUnit: "1s",
      duration: duration,
      preAllocatedVUs: 150,
      maxVUs: 3000,
    },
  },
  summaryTrendStats: ["avg", "min", "med", "max", "p(90)", "p(95)", "p(99)"],
};

export default function () {
  const payload = buildPayload(cfg.batchSize, cfg.blogCount);
  const res = http.post(`${cfg.baseUrl}/v1/ingest`, payload, {
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${cfg.apiKey}`,
    },
  });

  check(res, {
    "status is 202 or 503": (r) => r.status === 202 || r.status === 503,
  });
}

export function handleSummary(data) {
  const slug = `saturation-${targetRps * cfg.batchSize}eps`;
  const summary = buildSummary(data, {
    base_url: cfg.baseUrl,
    scenario: "saturation",
    batch_size: cfg.batchSize,
  });

  return {
    [`benchmarks/results/${slug}.json`]: summary,
    stdout: summary,
  };
}
