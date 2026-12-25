import type { ServiceRef } from "./types";

/** Lines kept per log view; older ones fall off. */
export const LOG_CAP = 2000;

/**
 * How much backlog a log view starts with, like `dock logs`: the last
 * `tail` lines (0 for all, and never more than the LOG_CAP a view keeps),
 * only those newer than `since` (10m, 1h, an RFC 3339 time) when set, and
 * before `until` (RFC 3339), which reads every line of that stretch
 * whatever `tail` says. `follow: false` reads the backlog only, for an
 * earlier release whose output was kept after its container went.
 */
export type Backlog = {
  tail: number;
  since?: string;
  until?: string;
  follow?: boolean;
};

/** The API path of a service, which its streams and logs hang under. */
export const serviceUrl = (ref: ServiceRef) =>
  `/api/v1/projects/${ref.project}/environments/${ref.environment}/services/${ref.service}`;

/** The stream of a release's output from `backlog` on. */
export function logsPath(
  ref: ServiceRef,
  release: number,
  { tail, since, until, follow = true }: Backlog,
) {
  const lines = until ? 0 : Math.min(tail || LOG_CAP, LOG_CAP);
  return `${serviceUrl(ref)}/logs?follow=${follow}&tail=${lines}&release=${release}${since ? `&since=${encodeURIComponent(since)}` : ""}${until ? `&until=${encodeURIComponent(until)}` : ""}`;
}
