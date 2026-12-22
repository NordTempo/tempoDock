import type { Release } from "../../data/types";

/** The releases that went live, newest first, each with when it did (ms). */
export const wentLive = (releases: Release[]) =>
  releases
    .flatMap((release) =>
      release.status === "active" || release.status === "superseded"
        ? [
            {
              release,
              t: Date.parse(release.finished_at ?? release.created_at),
            },
          ]
        : [],
    )
    .sort((a, b) => b.t - a.t);

/** When each release since `from` went live, as `LineChart` markers. */
export const releaseMarkers = (releases: Release[], from: number) =>
  wentLive(releases).flatMap(({ release: { number }, t }) =>
    t < from ? [] : [{ t, label: `r${number} went live`, short: `r${number}` }],
  );
