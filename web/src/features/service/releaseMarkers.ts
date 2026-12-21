import type { Release } from "../../data/types";

/** When each release since `from` went live, as `LineChart` markers. */
export const releaseMarkers = (releases: Release[], from: number) =>
  releases.flatMap((r) => {
    if (r.status !== "active" && r.status !== "superseded") return [];
    const t = Date.parse(r.finished_at ?? r.created_at);
    if (t < from) return [];
    return [{ t, label: `r${r.number} went live`, short: `r${r.number}` }];
  });
