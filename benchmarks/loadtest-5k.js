import http from "k6/http";
import { check } from "k6";
import { benchmarkConfig, buildMarkdownSummary, buildPayload, buildSummary } from "./benchmarks/config.js";

const cfg = benchmarkConfig();

export const options = {
  scenarios: {
    peak_5k: {
      executor: "ramping-arrival-rate",
      startRate: 300,
      timeUnit: "1s",
      preAllocatedVUs: 1000,
      maxVUs: 5000,
      stages: [
        { target: 1000, duration: "45s" },
        { target: 2500, duration: "45s" },
        { target: 5000, duration: "1m" },
        { target: 5000, duration: "30s" },
        { target: 0, duration: "30s" },
      ],
    },
  },
  thresholds: {
    http_req_failed: ["rate<0.02"],
    http_req_duration: ["p(95)<1500"],
  },
};

export default function () {
  const payload = buildPayload(cfg.batchSize, cfg.blogCount);
  const res = http.post(`${cfg.baseUrl}/api/ingest`, payload, {
    headers: { "Content-Type": "application/json" },
  });

  check(res, {
    "status is 202 or 503": (r) => r.status === 202 || r.status === 503,
  });
}

export function handleSummary(data) {
  const slug = `${cfg.benchmarkName}-peak-5k`;
  const summary = buildSummary(data, {
    base_url: cfg.baseUrl,
    scenario: "peak-5k",
    batch_size: cfg.batchSize,
  });
  const markdown = buildMarkdownSummary(data, {
    base_url: cfg.baseUrl,
    scenario: "peak-5k",
    batch_size: cfg.batchSize,
  });

  return {
    [`benchmarks/results/${slug}.json`]: summary,
    [`benchmarks/results/${slug}.md`]: markdown,
    stdout: summary,
  };
}
