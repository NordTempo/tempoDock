import { isDatabase } from "../../data/queries";
import type { ServiceView } from "../../data/types";
import { type MonitorView, monitorViews, viewsFor } from "../monitor/views";

/**
 * A service's tabs: label, route and G-sequence key.
 * Settings is always the last tab, at every level (project, service), so
 * "to change something, open its Settings" has one place to look. The
 * service's bar and the palette's "Run · web production" commands read
 * this list, so a new tab shows up everywhere. Kept out of ServiceBar so
 * the shell chunk doesn't pull the bar in.
 */
export const serviceTabs = [
  {
    label: "Overview",
    to: "/$org/$project/$environment/$service",
    key: "g o",
  },
  // Its signals over time, and under them logs, requests, traces, errors
  // and resources (features/monitor/views.ts).
  {
    label: "Monitor",
    to: "/$org/$project/$environment/$service/monitor",
    key: "g m",
  },
  // Releases and the audit trail; a release opens under it.
  {
    label: "Releases",
    to: "/$org/$project/$environment/$service/releases",
    key: "g h",
  },
  // Commands run once (ADR 0048), scheduled jobs (ADR 0054) and a shell
  // (ADR 0111). G J, "jobs".
  {
    label: "Run",
    to: "/$org/$project/$environment/$service/run",
    key: "g j",
  },
  {
    label: "Data",
    to: "/$org/$project/$environment/$service/data",
    key: "g b",
  },
  {
    label: "Variables",
    to: "/$org/$project/$environment/$service/variables",
    key: "g v",
  },
  {
    label: "Settings",
    to: "/$org/$project/$environment/$service/settings",
    key: "g s",
  },
] as const;

export type ServiceTab = (typeof serviceTabs)[number];

/** The tabs this service has: Data only on a database. */
export const tabsFor = (view: Pick<ServiceView, "service">) =>
  serviceTabs.filter((tab) => tab.label !== "Data" || isDatabase(view.service));

/** The shell on Run, opened by key and from the palette by those with admin. */
export const shellPlace = {
  label: "Shell",
  to: "/$org/$project/$environment/$service/shell",
  key: "g x",
} as const;

/**
 * A place on a service that can be kept from one service to the next: a
 * tab, or a view of Monitor.
 */
export type ServicePlace = ServiceTab | MonitorView;

/**
 * `place` where the service has it, for a link from one service to
 * another: else Monitor for a view it lacks, and its Overview for a tab.
 */
export function samePlace(
  place: ServicePlace,
  view: Pick<ServiceView, "service" | "domains">,
): ServicePlace {
  const kept = monitorViews.find((v) => v === place);
  if (kept) return viewsFor(view).includes(kept) ? kept : monitorViews[0];
  return tabsFor(view).some((t) => t === place) ? place : serviceTabs[0];
}
