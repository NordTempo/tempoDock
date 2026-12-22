import type { ServiceView } from "../../data/types";
import type { IconName } from "../../ui/icons";

/**
 * Monitor's views of a service, in order: label, route, icon and
 * G-sequence key. They share the charts and the time range above them. The
 * service's menu, the switch on narrow screens, the palette ("Errors · web
 * production") and the ? help read this list.
 */
export const monitorViews = [
  {
    label: "Logs",
    icon: "list",
    to: "/$org/$project/$environment/$service/monitor",
    key: "g l",
  },
  {
    label: "Requests",
    icon: "bars",
    to: "/$org/$project/$environment/$service/monitor/requests",
    key: "g t",
  },
  {
    label: "Traces",
    icon: "graph",
    to: "/$org/$project/$environment/$service/monitor/traces",
    key: "g y",
  },
  {
    label: "Errors",
    icon: "alert",
    to: "/$org/$project/$environment/$service/monitor/errors",
    key: "g e",
  },
  {
    label: "Resources",
    icon: "server",
    to: "/$org/$project/$environment/$service/monitor/resources",
    key: "g r",
  },
] as const satisfies readonly { icon: IconName; [key: string]: string }[];

export type MonitorView = (typeof monitorViews)[number];

/** The views a service has: requests, traces and errors need a domain. */
export const viewsFor = (view: Pick<ServiceView, "domains">) =>
  monitorViews.filter(
    ({ label }) =>
      label === "Logs" || label === "Resources" || view.domains.length > 0,
  );
