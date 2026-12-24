import type { Alert } from "../api/schema.ts";

/**
 * Inbox sections, in the order they show: agents waiting on a person,
 * problems users see, and problems they don't.
 */
export type Bucket = "waiting" | "affected" | "unaffected";

const affects = new Set([
  "uptime_down",
  "error_spike",
  "traffic_drop",
  "unhealthy",
  "crash_loop",
  "server_offline",
  "domain_error",
  "new_error",
  "error_regressed",
]);

const harmless = new Set([
  "deploy_failed",
  "disk",
  "memory",
  "cpu",
  "backup_failed",
  "job_failed",
  "update_failed",
  "connection_failed",
  "new_vulnerability",
  "certificate_failed",
  "host_security",
  "outgoing_refused",
  "outgoing_jump",
]);

const errorKinds = new Set(["new_error", "error_regressed", "error_spike"]);

/**
 * A new, returning or spiking error: the web's Errors page lists those,
 * so the Inbox, its badge and the lock screen leave them out.
 */
export const isErrorAlert = (a: Pick<Alert, "kind">) => errorKinds.has(a.kind);

type Ranked = Pick<Alert, "kind" | "severity" | "updated_at">;

/**
 * The Inbox section an open alert belongs in. A kind this app doesn't
 * know goes by its severity, so a new critical kind is never shown as
 * harmless.
 */
export function bucket(alert: Pick<Alert, "kind" | "severity">): Bucket {
  if (alert.kind === "access_request") return "waiting";
  if (affects.has(alert.kind)) return "affected";
  if (harmless.has(alert.kind)) return "unaffected";
  return alert.severity === "critical" ? "affected" : "unaffected";
}

/**
 * Sorts open alerts into Inbox sections, critical first and then newest
 * first within each.
 */
export function sections<T extends Ranked>(alerts: readonly T[]) {
  const out: Record<Bucket, T[]> = {
    waiting: [],
    affected: [],
    unaffected: [],
  };
  for (const alert of alerts) out[bucket(alert)].push(alert);
  for (const list of Object.values(out)) list.sort(byUrgency);
  return out;
}

function byUrgency(a: Ranked, b: Ranked) {
  if (a.severity !== b.severity) return a.severity === "critical" ? -1 : 1;
  return Date.parse(b.updated_at) - Date.parse(a.updated_at);
}
