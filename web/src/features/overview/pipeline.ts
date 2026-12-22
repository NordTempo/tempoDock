import type {
  EnvironmentView,
  ReleaseSummary,
  ServiceView,
} from "../../data/types";

// A project's environments in the order a release goes through them
// (ADR 0099), and what a failed one's settings differ in from where the
// same image works. Everything comes from the project overview.

/**
 * A project's environments in pipeline order: `previews` (one per pull
 * request, ADR 0056) apart, and `lanes`, the others with production last.
 */
export function stages(envs: readonly EnvironmentView[]) {
  const previews = envs.filter((e) => e.environment.preview);
  const rest = envs.filter((e) => !e.environment.preview);
  const lanes = [
    ...rest.filter((e) => e.environment.kind !== "production"),
    ...rest.filter((e) => e.environment.kind === "production"),
  ];
  return { previews, lanes };
}

/** One setting that differs: its name and the value on each side. */
export type SettingDiff = { label: string; from: string; to: string };

const settings: [string, (s: ServiceView["service"]) => string][] = [
  ["port", (s) => String(s.port || 8080)],
  ["memory", (s) => `${s.effective_memory_mb} MB`],
  ["CPUs", (s) => String(s.effective_cpus)],
  ["start command", (s) => s.start_command || "the image's"],
  ["health check path", (s) => s.health_check_path || "/"],
];

/** The settings `from` and `to` set differently, in `settings`' order. */
export function settingDiffs(from: ServiceView, to: ServiceView) {
  const diffs: SettingDiff[] = [];
  for (const [label, value] of settings) {
    const a = value(from.service);
    const b = value(to.service);
    if (a !== b) diffs.push({ label, from: a, to: b });
  }
  return diffs;
}

/**
 * The failed deploy that is still the news on a service: the overview's
 * last_failed_deploy (it survives a rollback and clears once a new image
 * or config deploys), else the latest release when it failed and nothing
 * newer serves. Once more releases came after it, it's history.
 */
export function failedNews(view: ServiceView): ReleaseSummary | undefined {
  const serving = view.service.active_release;
  const latest = view.latest_release;
  if (view.deploying) return undefined;
  const failed =
    view.last_failed_deploy ??
    (latest?.status === "failed" && latest.number > (serving ?? 0)
      ? latest
      : undefined);
  return failed &&
    serving !== failed.number &&
    (serving ?? 0) <= failed.number + 1
    ? failed
    : undefined;
}

/**
 * The other environment that serves the image a failed release tried,
 * and how its settings differ from this one's: the "works in staging"
 * line on a failed deploy. Pipeline order, the nearest lane first.
 */
export function servedElsewhere(
  envs: readonly EnvironmentView[],
  here: ServiceView,
  failed: ReleaseSummary,
) {
  const { lanes } = stages(envs);
  for (const e of lanes) {
    if (e.environment.name === here.service.environment) continue;
    const there = e.services.find((s) => s.service.name === here.service.name);
    if (there?.active_release?.image_id === failed.image_id) {
      return { view: there, diffs: settingDiffs(there, here) };
    }
  }
  return undefined;
}
