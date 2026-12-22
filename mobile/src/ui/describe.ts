import type { Alert, Release, ServiceOverview } from "../api/schema.ts";
import type { Bucket } from "../inbox/rank.ts";
import type { Tone } from "./theme.ts";

/** Where something is: "shop · production", or its server, or Dock itself. */
export function place(
  alert: Pick<Alert, "project" | "environment" | "server">,
) {
  const where = [alert.project, alert.environment].filter(Boolean).join(" · ");
  return where || alert.server || "Dock";
}

/** The host of a server URL, for telling accounts apart. */
export const host = (server: string) => new URL(server).host;

/** The dot an alert gets in its Inbox section. */
export function alertTone(
  alert: Pick<Alert, "severity">,
  section: Bucket,
): Tone {
  if (section === "waiting") return "info";
  return section === "affected" && alert.severity === "critical"
    ? "fail"
    : "warn";
}

type O = ServiceOverview;
type Facts = {
  service: {
    status?: Pick<
      NonNullable<O["service"]["status"]>,
      "state" | "health" | "server_offline"
    >;
  };
  active_release?: Pick<NonNullable<O["active_release"]>, "number">;
  last_failed_deploy?: Pick<NonNullable<O["last_failed_deploy"]>, "number">;
  deploying?: Pick<NonNullable<O["deploying"]>, "number" | "status">;
  uptime?: Pick<NonNullable<O["uptime"]>, "state">;
};

/**
 * A service's dot and the line under its name, from its overview: what
 * is wrong first, then what is going on, then its live release.
 */
export function serviceState(o: Facts): { tone: Tone; line: string } {
  const status = o.service.status;
  const active = o.active_release?.number;
  const failed = o.last_failed_deploy?.number;
  if (status?.server_offline) return { tone: "fail", line: "server offline" };
  if (o.uptime?.state === "down") return { tone: "fail", line: "down" };
  if (status?.state === "crashed") return { tone: "fail", line: "crashed" };
  if (status?.state === "restarting")
    return { tone: "fail", line: "restarting" };
  if (status?.health === "unhealthy")
    return { tone: "fail", line: "unhealthy" };
  if (status?.state === "none" && active)
    return { tone: "fail", line: "no container" };
  if (o.deploying) {
    return {
      tone: "warn",
      line: `release ${o.deploying.number} ${o.deploying.status.replace("_", " ")}`,
    };
  }
  if (failed && (!active || failed > active)) {
    return {
      tone: "warn",
      line: active
        ? `release ${failed} failed, ${active} serving`
        : `release ${failed} failed`,
    };
  }
  if (status?.state === "stopped") return { tone: "off", line: "stopped" };
  if (status?.state === "asleep") return { tone: "off", line: "asleep" };
  if (!active) return { tone: "off", line: "not deployed" };
  return { tone: "ok", line: `release ${active}` };
}

type ReleaseState = { tone: Tone; word: string };

const releaseStates: Record<Release["status"], ReleaseState> = {
  queued: { tone: "warn", word: "queued" },
  building: { tone: "warn", word: "building" },
  starting: { tone: "warn", word: "starting" },
  health_checking: { tone: "warn", word: "health checking" },
  active: { tone: "ok", word: "active" },
  failed: { tone: "fail", word: "failed" },
  superseded: { tone: "off", word: "replaced" },
  canceled: { tone: "off", word: "canceled" },
};

const isKnown = (status: string): status is Release["status"] =>
  Object.hasOwn(releaseStates, status);

/**
 * A release's dot and word, as the web says it. A status from a server
 * newer than the app reads as the server names it.
 */
export const releaseState = (status: string): ReleaseState =>
  isKnown(status)
    ? releaseStates[status]
    : { tone: "warn", word: status.replaceAll("_", " ") };
