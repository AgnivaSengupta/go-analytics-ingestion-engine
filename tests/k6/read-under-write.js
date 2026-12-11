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
  // Stats need a login session: SESSION is the ae_session cookie value from the browser.
  const to = new Date();
  const from = new Date(to.getTime() - 30 * 24 * 3600 * 1000);
  const range = `from=${from.toISOString()}&to=${to.toISOString()}`;
  const res = http.get(`${cfg.baseUrl}/v1/sites/${cfg.siteId}/overview?${range}`, {
    headers: { Cookie: `ae_session=${__ENV.SESSION}` },
  });

  check(res, {
    "status is 200": (r) => r.status === 200,
  });
}
