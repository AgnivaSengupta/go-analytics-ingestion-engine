"use client";

// The API lives behind the same origin (see next.config.ts rewrites), so the
// session cookie is sent automatically. On 401 the session has expired:
// send the user back to the login page.
export async function fetchWithAuth(input: string, options: RequestInit = {}): Promise<Response> {
  const response = await fetch(input, options);
  if (response.status === 401 && typeof window !== "undefined") {
    window.location.assign("/");
  }
  return response;
}

// Public URL of the analytics server, used in the tracking snippet. Defaults
// to this origin, which proxies /tracker.js and /v1/ingest to the server.
export function analyticsOrigin(): string {
  return process.env.NEXT_PUBLIC_ANALYTICS_URL ?? (typeof window !== "undefined" ? window.location.origin : "");
}
