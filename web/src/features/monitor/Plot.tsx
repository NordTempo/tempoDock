import { memo } from "react";
import type { Signal } from "./useSignals";

const W = 1000;
const H = 100;

/**
 * One signal as a static line with a faint wash under it, filling its
 * box: no axis or text of its own. The line breaks where nothing is
 * known. 5xx is red, refused requests amber, everything else white.
 */
export const Plot = memo(function Plot({
  signal: { key, values, top },
}: {
  signal: Signal;
}) {
  const x = (i: number) => ((i + 0.5) / values.length) * W;
  const y = (v: number) => H - (Math.min(v, top) / top) * H;
  let line = "";
  let area = "";
  let run: string[] = [];
  let first = 0;
  const flush = (end: number) => {
    if (run.length === 1) run.push(`${x(end) + 0.5},${run[0]?.split(",")[1]}`);
    if (run.length) {
      line += `M${run.join("L")}`;
      area += `M${x(first)},${H}L${run.join("L")}L${x(end)},${H}Z`;
    }
    run = [];
  };
  for (const [i, v] of values.entries()) {
    if (v === undefined) flush(i - 1);
    else {
      if (!run.length) first = i;
      run.push(`${x(i)},${y(v)}`);
    }
  }
  flush(values.length - 1);
  return (
    <svg
      viewBox={`0 0 ${W} ${H}`}
      preserveAspectRatio="none"
      className={`absolute inset-0 size-full overflow-visible ${key === "failed" ? "text-fail" : key === "refused" ? "text-warn" : "text-fg"}`}
      aria-hidden
    >
      <path d={area} fill="currentColor" fillOpacity={0.09} />
      <path
        d={line}
        fill="none"
        stroke="currentColor"
        strokeWidth={1.5}
        strokeLinejoin="round"
        strokeLinecap="round"
        vectorEffect="non-scaling-stroke"
      />
    </svg>
  );
});
