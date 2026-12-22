import { isDatabase } from "../../data/queries";
import type { ServiceView } from "../../data/types";
import type { IconName } from "../../ui/icons";
import { type MonitorView, monitorViews, viewsFor } from "../monitor/views";

/**
 * A service's tabs: label, route, icon, G-sequence key and group (watching
 * it, working with it, its record; the menu and the strip set groups apart).
 * Settings is always the last tab, at every level (project, service), so
 * "to change something, open its Settings" has one place to look. Tabs
 * every service has come first in each group, so they keep their place
 * from one service to the next. The service's menu, the tab strip
 * on narrow screens, the palette's "Logs · web
 * production" commands and the ? help all read this list, so a new tab
 * shows up everywhere. Kept out of ServiceHeader so the shell chunk
 * doesn't pull the header in.
 */
export const serviceTabs = [
  {
    label: "Overview",
    icon: "home",
    to: "/$org/$project/$environment/$service",
    key: "g o",
    group: "watch",
  },
  // Its signals over time, and under them logs, requests, traces, errors
  // and resources (features/monitor/views.ts).
  {
    label: "Monitor",
    icon: "activity",
    to: "/$org/$project/$environment/$service/monitor",
    key: "g m",
    group: "watch",
  },
  // Commands run once (ADR 0048) and scheduled jobs (ADR 0054), one tab
  // (ADR 0076). G J, "jobs".
  {
    label: "Jobs",
    icon: "bolt",
    to: "/$org/$project/$environment/$service/jobs",
    key: "g j",
    group: "operate",
  },
  // A terminal in the running container (ADR 0111), for those with admin
  {
    label: "Shell",
    icon: "terminal",
    to: "/$org/$project/$environment/$service/shell",
    key: "g x",
    group: "operate",
  },
  {
    label: "Data",
    icon: "database",
    to: "/$org/$project/$environment/$service/data",
    key: "g b",
    group: "operate",
  },
  {
    label: "Variables",
    icon: "key",
    to: "/$org/$project/$environment/$service/variables",
    key: "g v",
    group: "operate",
  },
  // Releases and the audit trail; a release opens under it (ADR 0076).
  {
    label: "History",
    icon: "history",
    to: "/$org/$project/$environment/$service/history",
    key: "g h",
    group: "record",
  },
  {
    label: "Settings",
    icon: "gear",
    to: "/$org/$project/$environment/$service/settings",
    key: "g s",
    group: "record",
  },
] as const satisfies readonly { icon: IconName; [key: string]: string }[];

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
 * The rows of a service's menu, by group: its tabs, with Monitor's views
 * in Monitor's place.
 */
export function menuFor(
  view: Pick<ServiceView, "service" | "domains">,
  canShell: boolean,
): ServicePlace[][] {
  const tabs = tabsFor(view, canShell);
  return (["watch", "operate", "record"] as const).map((group) =>
    tabs
      .filter((tab) => tab.group === group)
      .flatMap((tab): ServicePlace[] =>
        tab.label === "Monitor" ? viewsFor(view) : [tab],
      ),
  );
}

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
