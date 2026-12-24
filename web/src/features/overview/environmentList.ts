import type {
  ConnectedDatabase,
  EnvironmentView,
  ServiceView,
  TrafficPoint,
} from "../../data/types";
import { ago } from "../../ui/format.ts";
import { type State, serviceState, stepPhrase } from "../../ui/status.ts";
import type { Need } from "./needs.ts";
import { isSmall } from "./startOpen.ts";

/** What a service is for: reached at an address, working behind, or data. */
export type ServiceKind = "site" | "worker" | "data";

/** A service in an environment on the project page. */
export type ServiceLine = {
  view: ServiceView;
  kind: ServiceKind;
  needs: Need[];
};

/** An environment on the project page, with the services to show in it. */
export type EnvironmentLine = {
  view: EnvironmentView;
  name: string;
  services: ServiceLine[];
  /** The shared databases it is connected to. */
  databases: ConnectedDatabase[];
  /** What needs someone in the environment itself, not in one service. */
  needs: Need[];
  /** Everything that needs someone in it, also in services not shown. */
  allNeeds: Need[];
  /** Its newest release's time, in ms; undefined when never deployed. */
  deployed: number | undefined;
};

/** When a service last deployed, as the API writes it. */
export const deployedAt = (s: ServiceView) =>
  (s.deploying ?? s.latest_release)?.created_at;

const kindOrder: Record<ServiceKind, number> = { site: 0, worker: 1, data: 2 };
const inTrouble = (l: { needs: readonly Need[] }) => Number(l.needs.length > 0);

const newest = (l: EnvironmentLine) =>
  l.deployed ?? Date.parse(l.view.environment.created_at);

/**
 * A project's environments as its page lists them: `lasting`, production
 * first, and `pulls`, one per pull request, those that need someone first
 * and then the newest. `text` keeps the services whose name or address
 * has it, and every service of an environment or pull request that has
 * it; `onlyNeeds` keeps what needs someone.
 */
export function listEnvironments({
  environments,
  needs,
  isData,
  text = "",
  onlyNeeds = false,
}: {
  environments: readonly EnvironmentView[];
  needs: readonly Need[];
  isData: (s: ServiceView) => boolean;
  text?: string;
  onlyNeeds?: boolean;
}): { lasting: EnvironmentLine[]; pulls: EnvironmentLine[] } {
  const wanted = text.trim().toLowerCase();
  const has = (...texts: (string | undefined)[]) =>
    texts.some((t) => t?.toLowerCase().includes(wanted));
  const troubleFirst = !isSmall(environments);

  const lines = environments.flatMap((view): EnvironmentLine[] => {
    const { name, preview } = view.environment;
    const here = needs.filter((n) => n.environment === name);
    const own = here.filter((n) => !n.service);
    const named = has(name, preview?.title, preview && `#${preview.number}`);
    const services = view.services
      .map((s) => ({
        view: s,
        kind: isData(s)
          ? ("data" as const)
          : s.domains.length > 0
            ? ("site" as const)
            : ("worker" as const),
        needs: here.filter((n) => n.service === s.service.name),
      }))
      .filter(
        (s) =>
          (!onlyNeeds || s.needs.length > 0) &&
          (named ||
            has(s.view.service.name, ...s.view.domains.map((d) => d.hostname))),
      )
      .sort(
        (a, b) =>
          (troubleFirst ? inTrouble(b) - inTrouble(a) : 0) ||
          kindOrder[a.kind] - kindOrder[b.kind],
      );
    const databases = onlyNeeds
      ? []
      : view.databases.filter((d) => named || has(d.name, d.database, d.data));
    if (
      services.length + databases.length === 0 &&
      (!named || (onlyNeeds && own.length === 0))
    )
      return [];
    const times = view.services.flatMap((s) => {
      const at = deployedAt(s);
      return at ? [Date.parse(at)] : [];
    });
    const deployed = times.length > 0 ? Math.max(...times) : undefined;
    return [
      { view, name, services, databases, needs: own, allNeeds: here, deployed },
    ];
  });

  const production = (l: EnvironmentLine) =>
    Number(l.view.environment.kind === "production");
  const troubled = (l: EnvironmentLine) => Number(l.allNeeds.length > 0);
  return {
    lasting: lines
      .filter((l) => !l.view.environment.preview)
      .sort((a, b) => production(b) - production(a)),
    pulls: lines
      .filter((l) => l.view.environment.preview)
      .sort((a, b) => troubled(b) - troubled(a) || newest(b) - newest(a)),
  };
}

const pullsShown = 8;

/** The first pull requests, with those in `keep`; one over is no reason to fold. */
export const firstPulls = (
  pulls: readonly EnvironmentLine[],
  keep: (l: EnvironmentLine) => boolean,
) =>
  pulls.filter(
    (l, i) => i < pullsShown || pulls.length === pullsShown + 1 || keep(l),
  );

/**
 * What a row says of a service beside its name: the step of a deploy in
 * flight, that it isn't running on purpose, its address, a database's
 * last backup, else its release.
 */
export function factOf({ view, kind }: ServiceLine): string {
  const { service, deploying, backup, domains } = view;
  const serving = service.active_release;
  if (deploying) {
    const step = `r${deploying.number} ${stepPhrase[deploying.status]}`;
    return serving ? `${step}, r${serving} keeps serving` : step;
  }
  if (service.staged === "archive") return "archive staged";
  if (service.staged === "create") return "staged";
  if (service.stopped_at) return "stopped";
  if (!serving) return "not deployed";
  if (kind === "data") {
    if (!backup) return "no backups";
    if (backup.status === "running") return "backing up";
    if (backup.error && backup.status === "succeeded")
      return "backup incomplete";
    if (backup.status === "succeeded")
      return `backup ${ago(backup.finished_at ?? backup.started_at)}`;
  }
  const domain = domains.find((d) => d.status === "active") ?? domains[0];
  return domain?.hostname ?? `r${serving}`;
}

/**
 * The state an environment's mark shows while nothing needs someone:
 * moving, deploying or asleep, else that something runs.
 */
export function environmentState({ environment, services }: EnvironmentView) {
  if (environment.moving)
    return { tone: "prog", glyph: "◐", label: "moving" } satisfies State;
  const sleep = environment.sleep?.state ?? "awake";
  if (sleep === "asleep")
    return { tone: "info", glyph: "◌", label: "asleep" } satisfies State;
  if (sleep !== "awake")
    return {
      tone: "prog",
      glyph: "◐",
      label: sleep === "waking" ? "waking" : "going to sleep",
    } satisfies State;
  if (services.some((s) => s.deploying))
    return { tone: "prog", glyph: "◐", label: "deploying" } satisfies State;
  const states = services.map(serviceState);
  return (
    states.find((s) => s.tone === "ok") ??
    states[0] ??
    ({ tone: "mut", glyph: "○", label: "no services" } satisfies State)
  );
}

const day = 86_400_000;

/**
 * The last 24 hours of a service's requests as `slots` equal parts, for
 * a small graph; undefined when nobody came, which is no graph.
 */
export function requestsPerSlot(
  points: readonly Pick<TrafficPoint, "time" | "requests">[],
  slots = 72,
  now = Date.now(),
): number[] | undefined {
  const values = Array<number>(slots).fill(0);
  for (const { time, requests } of points) {
    const slot = Math.floor(((Date.parse(time) - now + day) / day) * slots);
    if (slot >= 0)
      values[Math.min(slot, slots - 1)] =
        (values[Math.min(slot, slots - 1)] ?? 0) + requests;
  }
  return values.some((v) => v > 0) ? values : undefined;
}
