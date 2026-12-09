import type { Release } from "../api/schema.ts";

type R = Pick<Release, "number" | "status" | "from_release" | "image_id">;

/**
 * The release a rollback goes back to: the newest replaced one that the
 * serving release isn't already a copy of (rolling back to that would
 * change nothing). Releases come newest first.
 */
export function rollbackTarget<T extends R>(releases: readonly T[]) {
  const active = releases.find((r) => r.status === "active");
  return releases.find(
    (r) =>
      r.status === "superseded" &&
      !(active?.from_release === r.number && active.image_id === r.image_id),
  );
}

/** What a release runs, for a person: its commit's first line, else its image. */
export function releaseWhat(
  r: Pick<Release, "commit" | "image_ref" | "image_id">,
) {
  const message = r.commit?.message.split("\n")[0]?.trim();
  if (message) return `${r.commit?.sha.slice(0, 7)} ${message}`;
  return r.image_ref || r.image_id.replace(/^sha256:/, "").slice(0, 12);
}
