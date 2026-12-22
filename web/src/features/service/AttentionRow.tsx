import type { ReactNode } from "react";

/**
 * One row of NeedsAttention: a coloured mark, what is wrong, and the
 * action at the end. VulnRow uses it too.
 */
export function AttentionRow({
  tone,
  action,
  children,
}: {
  tone: "fail" | "warn";
  action: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex items-center gap-x-3 border-b border-soft py-2 max-sm:items-baseline">
      <span
        aria-hidden
        className={`w-3 flex-none text-center ${tone === "fail" ? "text-fail" : "text-warn"}`}
      >
        {tone === "fail" ? "✕" : "▲"}
      </span>
      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-1.5">
        <p className="min-w-0 flex-1 basis-60">{children}</p>
        <span className="flex items-center gap-2">{action}</span>
      </div>
    </div>
  );
}
