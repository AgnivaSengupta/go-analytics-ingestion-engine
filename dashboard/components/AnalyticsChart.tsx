"use client";

import React from "react";
import {
  ResponsiveContainer,
  Line,
  XAxis,
  YAxis,
  CartesianGrid,
  Tooltip,
  AreaChart,
  LineChart,
} from "recharts";

// ─── Types ───────────────────────────────────────────────────────────────────

type OverviewTimeseries = {
  bucket_start: string;
  pageviews: number;
  visitors: number;
  sessions: number;
};

type ChartDataPoint = {
  name: string;
  pageviews: number;
  visitors: number;
};

export type AnalyticsChartProps = {
  /** Real timeseries from GET /v1/sites/:id/overview */
  timeseries?: OverviewTimeseries[];
  days?: number;
};

// ─── Helpers ─────────────────────────────────────────────────────────────────

/**
 * Format an ISO bucket_start into a short readable label.
 *  - Day-interval  → "Apr 1"
 *  - Hour-interval → "14:00"
 */
function formatBucket(isoString: string): string {
  const date = new Date(isoString);
  if (date.getUTCHours() === 0 && date.getUTCMinutes() === 0) {
    return date.toLocaleDateString("en-US", {
      month: "short",
      day: "numeric",
      timeZone: "UTC",
    });
  }
  return date.toLocaleTimeString("en-US", {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
    timeZone: "UTC",
  });
}

// ─── Tooltip ─────────────────────────────────────────────────────────────────

// eslint-disable-next-line @typescript-eslint/no-explicit-any
const CustomTooltip = ({ active, payload, label }: any) => {
  if (active && payload && payload.length) {
    return (
      <div className="bg-white px-4 py-3 border border-gray-100 rounded-xl shadow-lg text-sm flex flex-col gap-2 min-w-[200px]">
        <div className="flex items-center gap-2 text-gray-800 font-medium pb-1 border-b border-gray-100 mb-1">
          <svg
            width="15"
            height="15"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeLinecap="round"
            strokeLinejoin="round"
            className="text-gray-500"
          >
            <rect width="18" height="18" x="3" y="4" rx="2" ry="2" />
            <line x1="16" x2="16" y1="2" y2="6" />
            <line x1="8" x2="8" y1="2" y2="6" />
            <line x1="3" x2="21" y1="10" y2="10" />
          </svg>
          {label}
        </div>
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2">
            <span className="w-2.5 h-2.5 rounded-sm bg-indigo-600" />
            <span className="text-gray-500">Page views</span>
          </div>
          <span className="font-semibold text-gray-800">
            {(payload[0]?.value ?? 0).toLocaleString()}
          </span>
        </div>
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2">
            <span className="w-2.5 h-2.5 rounded-sm bg-emerald-400" />
            <span className="text-gray-500">Visitors</span>
          </div>
          <span className="font-semibold text-gray-800">
            {(payload[1]?.value ?? 0).toLocaleString()}
          </span>
        </div>
      </div>
    );
  }
  return null;
};

// ─── Chart ───────────────────────────────────────────────────────────────────

function generateEmptyTimeline(daysBack: number) {
  const timeline = [];
  for (let i = daysBack; i >= 0; i--) {
    const date = new Date();
    date.setDate(date.getDate() - i);
    // Format to match your API's bucket_start or your chart's expected name format
    timeline.push({
      name: date.toLocaleDateString("en-US", { month: "short", day: "numeric" }),
      pageviews: 0,
      visitors: 0,
    });
  }
  return timeline;
}

export function AnalyticsChart({ timeseries, days=30 }: AnalyticsChartProps) {
  // Transform real API data into Recharts-ready shape.
  // Falls back to empty array (chart renders a flat zero-line) when no data.
  
  const baseTimeline = generateEmptyTimeline(days)
  
  const realData: ChartDataPoint[] =
    timeseries && timeseries.length > 0
      ? timeseries.map((point) => ({
          name: formatBucket(point.bucket_start),
          pageviews: point.pageviews,
          visitors: point.visitors,
        }))
      : [];
  
  const chartData = baseTimeline.map(emptyDay => {
    // Find if we have real data for this day
    const matchingRealData = realData.find(d => d.name === emptyDay.name);
    // If we do, use it. If not, fallback to the zeroes.
    return matchingRealData || emptyDay;
  })

  // Compute a dynamic Y-axis ceiling so the chart always uses the full height.
  const maxValue = chartData.reduce(
    (acc, d) => Math.max(acc, d.pageviews, d.visitors),
    1,
  );
  const yMax = Math.ceil(maxValue / 10) * 10; // round up to nearest 10
  const yTicks = [0, Math.round(yMax / 2), yMax];

  return (
    <div className="w-full h-full min-h-[300px]">
      <ResponsiveContainer width="100%" height="100%">
        <LineChart
          data={chartData}
          margin={{ top: 20, right: 10, left: -20, bottom: 0 }}
        >
          <CartesianGrid
            strokeDasharray="0"
            vertical={false}
            stroke="#f3f4f6"
          />
          <XAxis
            dataKey="name"
            axisLine={false}
            tickLine={false}
            tick={{ fill: "#9ca3af", fontSize: 13 }}
            dy={10}
            minTickGap={30}
            interval="preserveStartEnd"
          />
          <YAxis
            axisLine={false}
            tickLine={false}
            tick={{ fill: "#9ca3af", fontSize: 13 }}
            ticks={yTicks}
            tickFormatter={(val) => {
              if (val === 0) return "0";
              if (val >= 1000) return `${(val / 1000).toFixed(1)}k`;
              return `${val}`;
            }}
          />
          <Tooltip
            content={<CustomTooltip />}
            cursor={{ stroke: "#f3f4f6", strokeWidth: 40, opacity: 0.5 }}
          />
          <Line
            type="monotone"
            dataKey="pageviews"
            stroke="#4f46e5"
            strokeWidth={2.5}
            dot={false}
            activeDot={{ r: 4, strokeWidth: 0, fill: "#4f46e5" }}
          />
          <Line
            type="monotone"
            dataKey="visitors"
            stroke="#34d399"
            strokeWidth={2.5}
            dot={false}
            activeDot={{ r: 4, strokeWidth: 0, fill: "#34d399" }}
          />
        </LineChart>
      </ResponsiveContainer>
    </div>
  );
}
