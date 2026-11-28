import type { State } from "../../ui/status";
import { type Builder, mb } from "./data";

/** BuildKit's state on a builder, with what runs there now. */
export function buildkitState(b: Builder, running: number): State {
  if (b.status !== "online")
    return { tone: "fail", glyph: "○", label: b.status };
  switch (b.buildkit) {
    case "running":
      return running > 0
        ? { tone: "ok", glyph: "●", label: "building" }
        : { tone: "ok", glyph: "●", label: "idle" };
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
