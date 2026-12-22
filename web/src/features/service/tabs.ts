import { isDatabase } from "../../data/queries";
import type { ServiceView } from "../../data/types";
import { type MonitorView, monitorViews, viewsFor } from "../monitor/views";

/**
 * A service's tabs: label, route, G-sequence key and group (watching it,
 * working with it, its record; the strip draws a line between groups).
 * Settings is always the last tab, at every level (project, service), so
 * "to change something, open its Settings" has one place to look. Tabs
 * every service has come first in each group, so they keep their place
 * from one service to the next. The tab strip, the palette's "Logs · web
 * production" commands and the ? help all read this list, so a new tab
 * shows up everywhere. Kept out of ServiceHeader so the shell chunk
 * doesn't pull the header in.
 */
export const serviceTabs = [
  {
    label: "Overview",
    to: "/$org/$project/$environment/$service",
    key: "g o",
    group: "watch",
  },
  // Its signals over time, and under them logs, requests, traces, errors
  // and resources (features/monitor/views.ts).
  {
    label: "Monitor",
    to: "/$org/$project/$environment/$service/monitor",
    key: "g m",
    group: "watch",
  },
  // Commands run once (ADR 0048) and scheduled jobs (ADR 0054), one tab
  // (ADR 0076). G J, "jobs".
  {
    label: "Jobs",
    to: "/$org/$project/$environment/$service/jobs",
    key: "g j",
    group: "operate",
  },
  // A terminal in the running container (ADR 0111), for those with admin
  {
    label: "Shell",
    to: "/$org/$project/$environment/$service/shell",
    key: "g x",
    group: "operate",
  },
  {
    label: "Data",
    to: "/$org/$project/$environment/$service/data",
    key: "g b",
    group: "operate",
  },
  {
    label: "Variables",
    to: "/$org/$project/$environment/$service/variables",
    key: "g v",
    group: "operate",
  },
  // Releases and the audit trail; a release opens under it (ADR 0076).
  {
    label: "History",
    to: "/$org/$project/$environment/$service/history",
    key: "g h",
    group: "record",
  },
  {
    label: "Settings",
    to: "/$org/$project/$environment/$service/settings",
    key: "g s",
    group: "record",
  },
] as const;

export type ServiceTab = (typeof serviceTabs)[number];

/**
 * The tabs this service has: Data only on a database, Shell only for
 * those who may open one (canShell).
 */
export const tabsFor = (
  view: Pick<ServiceView, "service">,
  canShell: boolean,
) =>
  serviceTabs.filter((tab) => {
    switch (tab.label) {
      case "Shell":
        return canShell;
      case "Data":
        return isDatabase(view.service);
      default:
        return true;
    }
  });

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
  canShell: boolean,
): ServicePlace {
  if (!("group" in place))
    return viewsFor(view).includes(place) ? place : monitorViews[0];
  return tabsFor(view, canShell).includes(place) ? place : serviceTabs[0];
}
