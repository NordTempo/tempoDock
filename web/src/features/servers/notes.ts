import type { Server } from "../../data/types";
import { ago, plural, size, until } from "../../ui/format.ts";
import { type Tone, versionBehind } from "../../ui/status.ts";

type Note = { tone: Tone; says: string; next?: string };

/**
 * What the servers list says under a server: what is wrong (`says`) and what
 * follows from it (`next`), worst first. Empty for a server that is fine; a
 * `mut` note asks for nothing (needsLook). `full` is one nearly out of
 * memory, `alone` the only server there is.
 */
export function serverNotes(
  s: Server,
  {
    controlPlane,
    full,
    alone,
  }: { controlPlane: string; full: boolean; alone: boolean },
): Note[] {
  switch (s.status) {
    case "revoked":
      return [];
    case "joining":
      return [{ tone: "prog", says: "Joining.", next: joinStep(s) }];
    case "incompatible":
      return [
        {
          tone: "warn",
          says: `${s.version ? `Dock ${s.version}` : "Its dock"} is too old to deploy to.`,
          next: "Upgrade it there.",
        },
      ];
  }
  const notes: Note[] = [];
  if (s.status === "offline")
    notes.push({
      tone: "fail",
      says: s.last_seen_at
        ? `Offline, last seen ${ago(s.last_seen_at)}.`
        : "Offline, never connected.",
      next: s.environments
        ? `Its ${plural(s.environments, "environment")} ${s.environments === 1 ? "keeps" : "keep"} running but can't be deployed.`
        : s.local
          ? undefined
          : "Nothing is placed here; it is safe to remove.",
    });
  else if (full)
    notes.push({
      tone: "warn",
      says: s.usage
        ? `${size(s.usage.memory_total_bytes - s.usage.memory_used_bytes)} of memory left.`
        : "Nearly out of memory.",
      next: "Services may be killed. Move something off it, or add a server.",
    });
  if (s.version && controlPlane && s.version !== controlPlane)
    notes.push(
      versionBehind(s.version, controlPlane)
        ? {
            tone: "warn",
            says: `Runs dock ${s.version}.`,
            next: "Upgrade it to match the rest.",
          }
        : { tone: "mut", says: `Runs dock ${s.version}.` },
    );
  if (alone)
    notes.push({
      tone: "mut",
      says: "Runs the control plane and every app.",
      next: "Add a second server to spread the load.",
    });
  return notes;
}

/** Whether notes hold one that puts the server at the top of the list. */
export const needsLook = (notes: readonly Note[]) =>
  notes.some((n) => n.tone !== "mut");

function joinStep(s: Server) {
  if (!s.join_expires_at) return "Waiting for it to connect.";
  if (Date.parse(s.join_expires_at) <= Date.now())
    return "The token expired. Remove it and add it again.";
  const left = until(s.join_expires_at);
  return `The token expires ${left === "now" ? left : `in ${left}`}.`;
}

/**
 * A server's environments in the list: how many run there now (`count`, with
 * `orgs`, how many organizations they are of) and why no more will come
 * (`note`).
 */
export function environmentsHere(s: Server): {
  count?: string;
  orgs?: string;
  note?: string;
} {
  const all = s.org_environments ?? [];
  const using = new Set(
    all.filter((e) => e.projects?.length).map((e) => e.org),
  );
  const note = placementNote(s);
  if (s.environments)
    return {
      count: String(s.environments),
      orgs:
        using.size && !note ? plural(using.size, "organization") : undefined,
      note,
    };
  if (note || s.status === "joining") return { note };
  return { count: all.length ? "none" : "none yet" };
}

function placementNote(s: Server) {
  if (s.status === "revoked")
    return s.revoked_at ? `revoked ${ago(s.revoked_at)}` : "revoked";
  if (s.status === "joining") return undefined;
  if (!s.all_orgs && !s.orgs?.length) return "closed to every organization";
  return s.org_environments?.length && !s.org_environments.some((e) => e.listed)
    ? "nothing new goes here"
    : undefined;
}
