export function benchmarkConfig() {
  return {
    baseUrl: __ENV.BASE_URL || "http://localhost:8081",
    batchSize: Number(__ENV.BATCH_SIZE || 10),
    blogCount: Number(__ENV.POST_COUNT || 25),
    benchmarkName: __ENV.BENCHMARK_NAME || "local",
    // Public ingest API key and matching site_id, seeded via
    // benchmarks/seed-benchmark-site.sh before the run.
    apiKey: __ENV.API_KEY || "",
    siteId: __ENV.SITE_ID || "",
  };
}

function metricValue(metrics, metricName, key, fallback = 0) {
  return metrics?.[metricName]?.values?.[key] ?? fallback;
}

function benchmarkSummary(metrics, extra = {}) {
  const requestRate = metricValue(metrics, "http_reqs", "rate");
  const batchSize = extra.batch_size ?? 0;

  return {
    benchmark: extra,
    throughput_rps: requestRate,
    throughput_eps: requestRate * batchSize,
    http_requests_total: metricValue(metrics, "http_reqs", "count"),
    error_rate: metricValue(metrics, "http_req_failed", "rate"),
    accepted_events_total: metricValue(metrics, "accepted_events", "count"),
    rejected_events_total: metricValue(metrics, "rejected_events", "count"),
    latency_ms: {
      p50: metricValue(metrics, "http_req_duration", "med"),
      p95: metricValue(metrics, "http_req_duration", "p(95)"),
      p99: metricValue(metrics, "http_req_duration", "p(99)"),
    },
    iteration_latency_ms: {
      p50: metricValue(metrics, "iteration_duration", "med"),
      p95: metricValue(metrics, "iteration_duration", "p(95)"),
      p99: metricValue(metrics, "iteration_duration", "p(99)"),
    },
  };
}

export function buildEvent(index, postCount, siteId) {
  const path = `/posts/${(__ITER + index) % postCount}`;
  return {
    event_id: `evt-${__VU}-${__ITER}-${index}`,
    site_id: siteId,
    visitor_id: `visitor-${__VU}`,
    session_id: `session-${__VU}-${Math.floor(__ITER / 3)}`,
    event_name: index % 2 === 0 ? "page_view" : "heartbeat",
    event_type: "page",
    occurred_at: new Date().toISOString(),
    page_url: `https://bench.local${path}`,
    page_path: path,
    referrer: "https://example.com/",
    user_agent: "k6-load-test",
  };
}

export function buildPayload(batchSize, postCount) {
  const siteId = benchmarkConfig().siteId;
  const events = [];
  for (let i = 0; i < batchSize; i += 1) {
    events.push(buildEvent(i, postCount, siteId));
  }
  return JSON.stringify({ events });
}

export function buildSummary(data, extra = {}) {
  return JSON.stringify(benchmarkSummary(data.metrics, extra), null, 2);
}

export function buildMarkdownSummary(data, extra = {}) {
  const summary = benchmarkSummary(data.metrics, extra);
  return `# Benchmark Summary

- Scenario: ${extra.scenario ?? "unknown"}
- Base URL: ${extra.base_url ?? "unknown"}
- Batch size: ${extra.batch_size ?? "unknown"}
- Throughput (RPS): ${summary.throughput_rps}
- Throughput (EPS): ${summary.throughput_eps}
- HTTP requests: ${summary.http_requests_total}
- Error rate: ${summary.error_rate}
- Accepted events: ${summary.accepted_events_total}
- Rejected events: ${summary.rejected_events_total}
- Request latency p50: ${summary.latency_ms.p50} ms
- Request latency p95: ${summary.latency_ms.p95} ms
- Request latency p99: ${summary.latency_ms.p99} ms
`;
}
