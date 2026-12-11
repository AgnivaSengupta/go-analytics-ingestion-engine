"use client";

import { Ellipsis, Trash2 } from "lucide-react";
import Link from "next/link";
import { useEffect, useState } from "react";
import { Area, AreaChart, ResponsiveContainer } from "recharts";
import { fetchWithAuth } from "@/lib/api";
import { change, TrendChip } from "./Trend";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "./ui/dropdown-menu";

export type Site = { id: string; name: string; url: string; created_at: string };

type Overview = {
  totals: { visitors: number; pageviews: number };
  timeseries: { bucket_start: string; visitors: number }[] | null;
};

type Stats = { visitors: number; pageviews: number; trend?: number; series: { v: number }[] };

const DAYS = 30;

function hostOf(url: string) {
  try {
    return new URL(url).host.replace(/^www\./, "");
  } catch {
    return url;
  }
}

// Last DAYS days plus the same-length window before it, for the trend.
async function loadStats(siteId: string): Promise<Stats> {
  const to = new Date();
  const from = new Date(to.getTime() - DAYS * 864e5);
  const prevFrom = new Date(from.getTime() - DAYS * 864e5);
  const get = async (a: Date, b: Date) => {
    const res = await fetchWithAuth(
      `/v1/sites/${siteId}/overview?from=${a.toISOString()}&to=${b.toISOString()}&interval=day`,
    );
    if (!res.ok) throw new Error("stats unavailable");
    return (await res.json()) as Overview;
  };
  const [cur, prev] = await Promise.all([get(from, to), get(prevFrom, from)]);
  return {
    visitors: cur.totals.visitors,
    pageviews: cur.totals.pageviews,
    trend: change(cur.totals.visitors, prev.totals.visitors),
    series: (cur.timeseries ?? []).map((p) => ({ v: p.visitors })),
  };
}

export function SiteCard({ site, onDelete }: { site: Site; onDelete: (site: Site) => void }) {
  // shortcut: two overview requests per card; add a batch stats endpoint if accounts get dozens of sites.
  const [stats, setStats] = useState<Stats | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    loadStats(site.id).then(setStats, () => setFailed(true));
  }, [site.id]);

  return (
    <div className="group relative flex flex-col rounded-lg border border-gray-200 bg-white p-5 shadow-sm transition-all hover:border-gray-900 hover:shadow-md focus-within:ring-2 focus-within:ring-gray-900/20">
      <div className="flex items-start gap-3">
        <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-md bg-gray-900 font-serif text-lg text-white">
          {site.name.trim().charAt(0).toUpperCase() || "?"}
        </div>
        <div className="min-w-0 flex-1">
          {/* The title link covers the whole card; the menu sits above it. */}
          <Link
            href={`/sites/${site.id}`}
            className="block truncate font-serif text-xl tracking-wide text-gray-900 outline-none after:absolute after:inset-0 after:rounded-lg"
          >
            {site.name}
          </Link>
          <p className="truncate font-mono text-xs text-gray-500">{hostOf(site.url)}</p>
        </div>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <button
              aria-label={`Actions for ${site.name}`}
              className="relative z-10 flex h-7 w-7 items-center justify-center rounded-md text-gray-400 hover:bg-gray-100 hover:text-gray-900 cursor-pointer"
            >
              <Ellipsis className="h-4 w-4" />
            </button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="rounded-md">
            <DropdownMenuItem className="cursor-pointer text-red-600 focus:text-red-600" onClick={() => onDelete(site)}>
              <Trash2 />
              Delete site
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>

      <div className="mt-4 h-14">
        {stats && stats.series.length > 1 ? (
          <ResponsiveContainer width="100%" height="100%">
            <AreaChart data={stats.series} margin={{ top: 4, right: 0, bottom: 0, left: 0 }}>
              <defs>
                <linearGradient id={`spark-${site.id}`} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor="#4f46e5" stopOpacity={0.25} />
                  <stop offset="100%" stopColor="#4f46e5" stopOpacity={0} />
                </linearGradient>
              </defs>
              <Area
                type="monotone"
                dataKey="v"
                stroke="#4f46e5"
                strokeWidth={1.5}
                fill={`url(#spark-${site.id})`}
                isAnimationActive={false}
              />
            </AreaChart>
          </ResponsiveContainer>
        ) : (
          <div className="flex h-full items-center justify-center rounded-md border border-dashed border-gray-200 text-xs text-gray-400">
            {stats ? "No traffic in the last 30 days" : failed ? "Stats unavailable" : ""}
          </div>
        )}
      </div>

      <div className="mt-4 flex items-end justify-between border-t border-gray-100 pt-4">
        <div>
          <p className="text-[11px] font-medium uppercase tracking-wider text-gray-500">Visitors · 30d</p>
          <div className="mt-1 flex items-center gap-2">
            {stats ? (
              <span className="font-serif text-2xl text-gray-900">{stats.visitors.toLocaleString()}</span>
            ) : (
              <span className="h-7 w-16 animate-pulse rounded bg-gray-100" />
            )}
            <TrendChip value={stats?.trend} />
          </div>
        </div>
        <div className="text-right">
          <p className="text-[11px] font-medium uppercase tracking-wider text-gray-500">Pageviews</p>
          {stats ? (
            <p className="mt-1 font-serif text-2xl text-gray-900">{stats.pageviews.toLocaleString()}</p>
          ) : (
            <span className="mt-1 ml-auto block h-7 w-16 animate-pulse rounded bg-gray-100" />
          )}
        </div>
      </div>
    </div>
  );
}

export function SiteCardSkeleton() {
  return (
    <div className="flex flex-col rounded-lg border border-gray-200 bg-white p-5 shadow-sm">
      <div className="flex items-center gap-3">
        <div className="h-10 w-10 animate-pulse rounded-md bg-gray-100" />
        <div className="flex-1 space-y-2">
          <div className="h-5 w-32 animate-pulse rounded bg-gray-100" />
          <div className="h-3 w-24 animate-pulse rounded bg-gray-100" />
        </div>
      </div>
      <div className="mt-4 h-14 animate-pulse rounded-md bg-gray-50" />
      <div className="mt-4 h-12 border-t border-gray-100" />
    </div>
  );
}
