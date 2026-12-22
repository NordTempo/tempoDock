/** The left rule of a moment or a docs task, by the feature it belongs to. */
export const rails = {
  quiet: "border-edge",
  deploys: "border-deploys",
  errors: "border-errors",
  agents: "border-agents",
  analytics: "border-analytics",
  traces: "border-traces",
  status: "border-status",
  data: "border-data",
} as const;

export type Rail = keyof typeof rails;
