import type {
  DomainStaging,
  PendingChanges,
  ServiceView,
} from "../../data/types";

/**
 * Services that get a release when an environment's staged changes are
 * applied, as the API reports them (dependents through references too).
 */
export const releasedServices = (
  changes: PendingChanges,
  services: ServiceView[],
) => services.filter((s) => changes.redeploys.includes(s.service.name));

/**
 * Whether a new release has to stop the running one first: a service with
 * a volume, or with one staged, runs one copy at a time.
 */
export const stopsFirst = (changes: PendingChanges, { service }: ServiceView) =>
  !!service.active_release &&
  !service.stopped_at &&
  (!!service.stateful ||
    changes.volumes.some((v) => v.service === service.name));

/** The release a service gets next: "web r62", "web r1" for a new one. */
export const nextRelease = (s: ServiceView) =>
  `${s.service.name} r${(s.latest_release?.number ?? 0) + 1}`;

/**
 * A staged domain in words: "shop.example.com", "domain (generated)" for
 * one still to be generated, with "redirects to X" for a redirect and
 * "without the path in front" for a path whose service doesn't get it.
 */
export const stagedDomain = (d: DomainStaging) =>
  `${d.generated || !d.hostname ? "domain (generated)" : `domain ${d.hostname}`}${d.redirect_to ? ` redirects to ${d.redirect_to}` : ""}${d.strip_prefix ? " without the path in front" : ""}`;
