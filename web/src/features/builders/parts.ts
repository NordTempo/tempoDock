import type { State } from "../../ui/status";
import { type Builder, mb } from "./data";

/** BuildKit's state on a builder, with what runs there now. */
export function buildkitState(b: Builder, running: number): State {
  if (b.status !== "online")
    return { tone: "fail", glyph: "○", label: b.status };
  // The queue is live; BuildKit's state is read when the page opens, so a
  // build that started since says it runs.
  if (running > 0) return { tone: "ok", glyph: "●", label: "building" };
  switch (b.buildkit) {
    case "running":
      return { tone: "ok", glyph: "●", label: "idle" };
    case "stopped":
      return { tone: "mut", glyph: "○", label: "stopped" };
  }
  return { tone: "mut", glyph: "○", label: "unknown" };
}

/** A builder's caps in words: "6 GB · 8 CPU · 30 min". */
export function capsOf(b: Builder) {
  const cpus = b.cpus || b.effective_cpus;
  return [
    mb(b.memory_mb),
    cpus ? `${cpus} CPU` : "half its cores",
    `${b.timeout_minutes} min`,
  ].join(" · ");
}
