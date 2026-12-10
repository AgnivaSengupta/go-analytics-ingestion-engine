import { uuidv4 } from "https://jslib.k6.io/k6-utils/1.4.0/index.js";

export function benchmarkConfig() {
  const baseUrl = __ENV.BASE_URL || "http://localhost:8080";
  const apiKey = __ENV.API_KEY || "bm_local_benchmark_key_2026";
  const siteId = __ENV.SITE_ID || "00000000-0000-0000-0000-000000000b02";
  const benchmarkName = __ENV.BENCHMARK_NAME || "local-benchmark";
  const batchSize = Number(__ENV.BATCH_SIZE || 10);
  const blogCount = Number(__ENV.BLOG_COUNT || 100);

  return {
    baseUrl,
    apiKey,
    siteId,
    benchmarkName,
    batchSize,
    blogCount,
  };
}

export function buildPayload(batchSize, blogCount) {
  const cfg = benchmarkConfig();
  const paths = [
    "/posts/go-analytics-pipeline",
    "/posts/high-throughput-ingestion",
    "/posts/redis-streams-worker-pool",
    "/posts/postgres-advisory-locking",
    "/posts/hyperloglog-cardinality",
    "/docs/architecture",
    "/pricing",
    "/about",
  ];
  const countries = ["US", "DE", "GB", "FR", "IN", "JP", "CA", "AU"];
  const browsers = ["Chrome", "Firefox", "Safari", "Edge"];
  const osList = ["macOS", "Windows", "Linux", "iOS", "Android"];

  const events = [];
  for (let i = 0; i < batchSize; i++) {
    const idx = Math.floor(Math.random() * blogCount);
    const path = paths[Math.floor(Math.random() * paths.length)];
    const country = countries[Math.floor(Math.random() * countries.length)];
    const browser = browsers[Math.floor(Math.random() * browsers.length)];
    const os = osList[Math.floor(Math.random() * osList.length)];
    const now = new Date().toISOString();

    events.push({
      event_id: uuidv4(),
      site_id: cfg.siteId,
      event_name: "page_view",
      event_type: "page",
      visitor_id: `vis_${idx % 500}`,
      session_id: `ses_${idx % 1000}`,
      occurred_at: now,
      received_at: now,
      page_url: `https://bench.local${path}`,
      page_path: path,
      referrer: "https://google.com",
      user_agent: `Mozilla/5.0 (${os}) AppleWebKit/537.36 (KHTML, like Gecko) ${browser}/120.0`,
      ip_address: "127.0.0.1",
      schema_version: 1,
      context: {
        geo: { country: country },
        user_agent: { browser: browser, os_name: os, device_type: "desktop" },
      },
    });
  }

  return JSON.stringify({ events });
}

export function buildSummary(data, meta) {
  const rps = data.metrics.http_reqs ? data.metrics.http_reqs.values.rate : 0;
  const eps = rps * (meta.batch_size || 10);
  const dur = data.metrics.http_req_duration ? data.metrics.http_req_duration.values : {};

  return JSON.stringify(
    {
      benchmark: meta,
      throughput_rps: rps,
      throughput_eps: eps,
      http_requests_total: data.metrics.http_reqs ? data.metrics.http_reqs.values.count : 0,
      error_rate: data.metrics.http_req_failed ? data.metrics.http_req_failed.values.rate : 0,
      latency_ms: {
        p50: dur["p(50)"] || dur.med || 0,
        p95: dur["p(95)"] || 0,
        p99: dur["p(99)"] || 0,
      },
    },
    null,
    2
  );
}
