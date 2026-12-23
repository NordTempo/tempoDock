import type { ServiceView } from "../../data/types";

/**
 * Monitor's views of a service, in order: label, route and G-sequence
 * key. They share the charts and the time range above them. The service's
 * bar, the palette ("Errors · web production") and the ? help read this list.
 */
export const monitorViews = [
  {
    label: "Logs",
    to: "/$org/$project/$environment/$service/monitor",
    key: "g l",
  },
  {
    label: "Requests",
    to: "/$org/$project/$environment/$service/monitor/requests",
    key: "g t",
  },
  {
    label: "Outgoing",
    to: "/$org/$project/$environment/$service/monitor/outgoing",
    key: "g u",
  },
  {
    label: "Traces",
    to: "/$org/$project/$environment/$service/monitor/traces",
    key: "g y",
  },
  {
    label: "Errors",
    to: "/$org/$project/$environment/$service/monitor/errors",
    key: "g e",
  },
  {
    label: "Resources",
    to: "/$org/$project/$environment/$service/monitor/resources",
    key: "g r",
  },
] as const;

export type MonitorView = (typeof monitorViews)[number];

/** The views a service has: requests and errors need a domain. */
export const viewsFor = (view: Pick<ServiceView, "domains">) =>
  monitorViews.filter(
    ({ label }) =>
      (label !== "Requests" && label !== "Errors") || view.domains.length > 0,
  );
