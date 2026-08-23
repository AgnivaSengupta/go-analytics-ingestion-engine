import http from "k6/http";
import { check } from "k6";
import {
  benchmarkConfig,
  buildMarkdownSummary,
  buildPayload,
  buildSummary,
} from "./config.js";

const cfg = benchmarkConfig();

if (!cfg.apiKey || !cfg.siteId) {
  throw new Error(
    "API_KEY and SITE_ID are required (seed with benchmarks/seed-benchmark-site.sh)"
  );
}

const mode = __ENV.SCENARIO || "steady";

const scenarioOptions = {
  smoke: {
    smoke: {
      executor: "constant-vus",
      vus: 2,
      duration: "30s",
    },
  },
  steady: {
    steady: {
      executor: "ramping-arrival-rate",
      startRate: 100,
      timeUnit: "1s",
      preAllocatedVUs: 100,
      maxVUs: 1500,
      stages: [
        { target: 300, duration: "1m" },
        { target: 300, duration: "10m" },
        { target: 0, duration: "30s" },
      ],
    },
  },
  step: {
    step: {
      executor: "ramping-arrival-rate",
      startRate: 100,
      timeUnit: "1s",
      preAllocatedVUs: 200,
      maxVUs: 2500,
      stages: [
        { target: 250, duration: "1m" },
        { target: 500, duration: "1m" },
        { target: 1000, duration: "1m" },
        { target: 1500, duration: "1m" },
        { target: 0, duration: "30s" },
      ],
    },
  },
  spike: {
    spike: {
      executor: "ramping-arrival-rate",
      startRate: 100,
      timeUnit: "1s",
      preAllocatedVUs: 200,
      maxVUs: 3000,
      stages: [
        { target: 300, duration: "45s" },
        { target: 1800, duration: "20s" },
        { target: 1800, duration: "40s" },
        { target: 300, duration: "30s" },
        { target: 0, duration: "20s" },
      ],
    },
  },
  // Short matrix scenario for worker-count scaling runs (e2e-scale.sh):
  // 1m ramp to 300 req/s, 3m hold, 30s release (~4.5m total).
  scale: {
    scale: {
      executor: "ramping-arrival-rate",
      startRate: 100,
      timeUnit: "1s",
      preAllocatedVUs: 100,
      maxVUs: 1500,
      stages: [
        { target: 300, duration: "1m" },
        { target: 300, duration: "3m" },
        { target: 0, duration: "30s" },
      ],
    },
  },
};

export const options = {
  scenarios: scenarioOptions[mode],
  summaryTrendStats: ["avg", "min", "med", "max", "p(90)", "p(95)", "p(99)"],
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<1000"],
  },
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
  const slug = `${cfg.benchmarkName}-${mode}`;
  const summary = buildSummary(data, {
    base_url: cfg.baseUrl,
    scenario: mode,
    batch_size: cfg.batchSize,
  });
  const markdown = buildMarkdownSummary(data, {
    base_url: cfg.baseUrl,
    scenario: mode,
    batch_size: cfg.batchSize,
  });

  return {
    [`benchmarks/results/${slug}.json`]: summary,
    [`benchmarks/results/${slug}.md`]: markdown,
    stdout: summary,
  };
}
