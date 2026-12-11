import type { NextConfig } from "next";

// Server-side address of the Go analytics server.
const api = process.env.ANALYTICS_API_URL ?? "http://localhost:8080";

const nextConfig: NextConfig = {
  // Proxy the API through this origin so the session cookie is first-party.
  async rewrites() {
    return [
      { source: "/v1/:path*", destination: `${api}/v1/:path*` },
      { source: "/tracker.js", destination: `${api}/tracker.js` },
    ];
  },
};

export default nextConfig;
