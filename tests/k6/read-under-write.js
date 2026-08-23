import http from "k6/http";
import { check } from "k6";
import { benchmarkConfig } from "./config.js";

const cfg = benchmarkConfig();

export const options = {
  scenarios: {
    dashboard_reads: {
      executor: "constant-vus",
      vus: 10,
      duration: "30s",
    },
  },
  summaryTrendStats: ["avg", "min", "med", "max", "p(90)", "p(95)", "p(99)"],
};

export default function () {
  const res = http.get(`${cfg.baseUrl}/v1/sites/${cfg.siteId}/realtime`, {
    headers: {
      Authorization: `Bearer ${cfg.apiKey}`,
    },
  });

  check(res, {
    "status is 200": (r) => r.status === 200,
  });
}
