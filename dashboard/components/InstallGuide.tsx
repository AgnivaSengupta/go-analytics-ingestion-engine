"use client";

import { Check, Copy } from "lucide-react";
import { useEffect, useState } from "react";
import { fetchWithAuth } from "@/lib/api";

type Framework = "html" | "react" | "next";

type Step = { text: React.ReactNode; file?: string; code: string };

function guide(framework: Framework, siteId: string, apiKey: string, origin: string): Step[] {
  const config = `{
  siteId: "${siteId}",
  apiKey: "${apiKey}",
  endpoint: "${origin}/v1/ingest",
}`;
  const indented = (n: number) => config.replace(/\n/g, "\n" + " ".repeat(n));

  switch (framework) {
    case "html":
      return [
        {
          text: <>Paste this before the closing <code>&lt;/head&gt;</code> tag on every page.</>,
          file: "index.html",
          code: `<script src="${origin}/tracker.js"></script>
<script>
  window.analytics = new AnalyticsEngine(${indented(2)});
  analytics.trackPageView();
</script>`,
        },
      ];
    case "react":
      return [
        {
          text: <>Load the tracker in <code>index.html</code>, before your app&apos;s script.</>,
          file: "index.html",
          code: `<script src="${origin}/tracker.js"></script>`,
        },
        {
          text: <>Create a hook that records a page view on every route change.</>,
          file: "src/analytics.js",
          code: `import { useEffect } from "react";
import { useLocation } from "react-router-dom";

export const analytics = new window.AnalyticsEngine(${indented(0)});

export function usePageViews() {
  const { pathname } = useLocation();
  useEffect(() => {
    analytics.trackPageView();
  }, [pathname]);
}`,
        },
        {
          text: <>Call it once in your root component, inside the router.</>,
          file: "src/App.jsx",
          code: `import { usePageViews } from "./analytics";

export default function App() {
  usePageViews();
  return <Routes>{/* ... */}</Routes>;
}`,
        },
      ];
    case "next":
      return [
        {
          text: <>Add a client component that loads the tracker and records route changes.</>,
          file: "app/analytics.tsx",
          code: `"use client";

import Script from "next/script";
import { usePathname } from "next/navigation";
import { useEffect, useRef } from "react";

export function Analytics() {
  const pathname = usePathname();
  const tracker = useRef<any>(null);

  // Later navigations; the first page view is sent in onLoad.
  useEffect(() => {
    tracker.current?.trackPageView();
  }, [pathname]);

  return (
    <Script
      src="${origin}/tracker.js"
      onLoad={() => {
        tracker.current = new (window as any).AnalyticsEngine(${indented(8)});
        tracker.current.trackPageView();
      }}
    />
  );
}`,
        },
        {
          text: <>Render it once in your root layout.</>,
          file: "app/layout.tsx",
          code: `import { Analytics } from "./analytics";

export default function RootLayout({ children }) {
  return (
    <html lang="en">
      <body>
        {children}
        <Analytics />
      </body>
    </html>
  );
}`,
        },
      ];
  }
}

function CodeBlock({ file, code }: { file?: string; code: string }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    await navigator.clipboard.writeText(code);
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
  };
  return (
    <div className="mt-2 overflow-hidden rounded-md border border-zinc-800 bg-zinc-950">
      <div className="flex items-center justify-between border-b border-zinc-800 px-3 py-1.5 text-xs text-zinc-400">
        <span className="font-mono">{file}</span>
        <button
          type="button"
          onClick={copy}
          className="flex items-center gap-1 rounded px-1.5 py-0.5 hover:bg-zinc-800 hover:text-white cursor-pointer"
        >
          {copied ? <Check className="h-3.5 w-3.5 text-green-400" /> : <Copy className="h-3.5 w-3.5" />}
          {copied ? "Copied" : "Copy"}
        </button>
      </div>
      <pre className="overflow-x-auto p-3 text-xs leading-relaxed text-zinc-200">
        <code>{code}</code>
      </pre>
    </div>
  );
}

// Polls the realtime endpoint until the site's first event arrives.
function useFirstEvent(siteId: string) {
  const [seen, setSeen] = useState(false);
  useEffect(() => {
    if (seen) return;
    const id = setInterval(async () => {
      const res = await fetchWithAuth(`/v1/sites/${siteId}/realtime`).catch(() => null);
      if (!res?.ok) return;
      const data = (await res.json()) as { recent_events?: number };
      if ((data.recent_events ?? 0) > 0) setSeen(true);
    }, 3000);
    return () => clearInterval(id);
  }, [siteId, seen]);
  return seen;
}

const TABS: { id: Framework; label: string }[] = [
  { id: "html", label: "HTML" },
  { id: "react", label: "React" },
  { id: "next", label: "Next.js" },
];

export function InstallGuide({ siteId, apiKey, origin }: { siteId: string; apiKey: string; origin: string }) {
  const [framework, setFramework] = useState<Framework>("html");
  const seen = useFirstEvent(siteId);
  const steps = guide(framework, siteId, apiKey, origin);

  return (
    <div className="space-y-5">
      <div role="tablist" aria-label="Framework" className="inline-flex rounded-md border border-gray-200 bg-gray-50 p-0.5">
        {TABS.map((t) => (
          <button
            key={t.id}
            type="button"
            role="tab"
            aria-selected={framework === t.id}
            onClick={() => setFramework(t.id)}
            className={`rounded px-3 py-1 text-sm font-medium cursor-pointer ${
              framework === t.id ? "bg-white text-gray-900 shadow-sm" : "text-gray-500 hover:text-gray-900"
            }`}
          >
            {t.label}
          </button>
        ))}
      </div>

      <ol className="space-y-4">
        {steps.map((step, i) => (
          <li key={i} className="flex gap-3">
            <span className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-gray-900 text-[11px] font-semibold text-white">
              {i + 1}
            </span>
            <div className="min-w-0 flex-1 text-sm text-gray-700">
              {step.text}
              <CodeBlock file={step.file} code={step.code} />
            </div>
          </li>
        ))}
      </ol>

      <details className="rounded-md border border-gray-200 px-3 py-2 text-sm text-gray-700">
        <summary className="cursor-pointer font-medium text-gray-900">Track custom events (optional)</summary>
        <p className="mt-2">
          Use the same tracker instance for clicks, sign-ups or purchases. Properties are stored with the event.
        </p>
        <CodeBlock
          file="anywhere"
          code={`analytics.track("signup", "custom", { plan: "pro" });`}
        />
      </details>

      <div
        aria-live="polite"
        className={`flex items-center gap-2 rounded-md border px-3 py-2 text-sm ${
          seen ? "border-green-200 bg-green-50 text-green-700" : "border-gray-200 bg-gray-50 text-gray-600"
        }`}
      >
        {seen ? (
          <>
            <Check className="h-4 w-4" /> Receiving data. Your first visit has arrived.
          </>
        ) : (
          <>
            <span className="relative flex h-2.5 w-2.5">
              <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-amber-400 opacity-75" />
              <span className="relative inline-flex h-2.5 w-2.5 rounded-full bg-amber-500" />
            </span>
            Waiting for the first visit. Open your site after installing.
          </>
        )}
      </div>

      <p className="text-xs text-gray-500">
        The key can only send events for this site, so it is safe in page source. It is shown once; you can create
        another under API keys.
      </p>
    </div>
  );
}
