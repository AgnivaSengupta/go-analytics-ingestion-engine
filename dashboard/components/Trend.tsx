// % change from prev to cur, or undefined when there is no previous data.
export function change(cur?: number, prev?: number): number | undefined {
  if (cur === undefined || !prev) return undefined;
  return ((cur - prev) / prev) * 100;
}

export function TrendChip({ value }: { value?: number }) {
  if (value === undefined) return null;
  const up = value >= 0;
  return (
    <span
      className={`inline-flex items-center gap-1 text-[12px] font-semibold px-1.5 py-0.5 rounded-md border ${
        up ? "text-green-600 bg-green-50 border-green-100" : "text-red-600 bg-red-50 border-red-100"
      }`}
    >
      {up ? "↑" : "↓"} {Math.abs(value).toFixed(1)}%
    </span>
  );
}
