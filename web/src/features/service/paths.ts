import type {
  Domain,
  DomainPath,
  ProjectOverview,
  ServiceRef,
  ServiceView,
} from "../../data/types";
import { domainState, type State, serviceState } from "../../ui/status.ts";

/**
 * A typed path as Dock keeps it: "docs/", "/Docs" and "/docs/*" are all
 * "/docs", and "" while nothing is named. The server refuses the rest.
 */
export function normalizePath(text: string) {
  const path = text
    .trim()
    .toLowerCase()
    .replace(/\/\*$/, "")
    .replace(/^\/+|\/+$/g, "");
  return path && `/${path}`;
}

/**
 * What was typed as an address: "https://shop.example.com/api/" is the
 * hostname shop.example.com and the path /api, a hostname alone has "".
 */
export function splitAddress(text: string) {
  const address = text.trim().replace(/^https?:\/\//i, "");
  const slash = address.indexOf("/");
  if (slash < 0) return { host: address, path: "" };
  return {
    host: address.slice(0, slash).toLowerCase(),
    path: normalizePath(address.slice(slash)),
  };
}

/**
 * The paths of other services' domains that go to a service, those of
 * other projects last.
 */
export const pathsTo = (services: readonly ServiceView[], service: string) => [
  ...services
    .filter((s) => s.service.name !== service)
    .flatMap((s) => s.domains)
    .flatMap((d) => d.paths ?? [])
    .filter((p) => !p.other_project && p.service === service),
  ...(services.find((s) => s.service.name === service)?.paths ?? []),
];

/** Every service of some projects, for a path that goes between two. */
export const servicesOf = (projects: readonly ProjectOverview[]) =>
  projects.flatMap((p) => p.environments).flatMap((e) => e.services);

/**
 * The service a path of a domain in `here` goes to; undefined for one of a
 * project you can't see.
 */
export function goesTo(
  path: DomainPath,
  here: Pick<ServiceRef, "project" | "environment">,
): ServiceRef | undefined {
  if (!path.other_project)
    return {
      project: here.project,
      environment: here.environment,
      service: path.service,
    };
  return path.project && path.environment
    ? {
        project: path.project,
        environment: path.environment,
        service: path.service,
      }
    : undefined;
}

/** Whether two refs are the same service. */
export const same = (a: ServiceRef | undefined, b: ServiceRef | undefined) =>
  !!a &&
  !!b &&
  a.project === b.project &&
  a.environment === b.environment &&
  a.service === b.service;

const named = (other: boolean, service: string, project?: string) =>
  !other ? service : project ? `${service} in ${project}` : "another project";

/** The service a path goes to in words: "api", "ghost in blog". */
export const toName = (p: DomainPath) =>
  named(!!p.other_project, p.service, p.project);

/** The service a path's domain belongs to in words, as toName. */
export const ofName = (p: DomainPath) =>
  named(!!p.other_project, p.domain_service, p.domain_project);

/** All paths of a domain in an environment. */
export const pathsOf = (services: readonly ServiceView[], hostname: string) =>
  services.flatMap((s) => s.domains).find((d) => d.hostname === hostname)
    ?.paths ?? [];

/**
 * The path of the same domain that takes this one's requests without it:
 * the longest it is under. Without one the domain's own service does.
 */
export const pathAbove = (path: string, paths: readonly DomainPath[]) =>
  paths
    .filter((p) => path.startsWith(`${p.path}/`))
    .sort((a, b) => b.path.length - a.path.length)[0];

/**
 * A path's one status: its domain's while that isn't live, else the state
 * of the service it goes to. One of a project you can't see says only
 * whether it runs.
 */
export function pathState(
  path: DomainPath,
  to: ServiceView | undefined,
): State {
  if (path.domain_status !== "active")
    return domainState({
      status: path.domain_status,
      private: path.domain_private,
    });
  if (to) return serviceState(to);
  return path.running
    ? { tone: "ok", glyph: "●", label: "running" }
    : { tone: "mut", glyph: "○", label: "not running" };
}

const asks: Record<DomainPath["access"], string> = {
  public: "open to anyone",
  password: "asks for a password",
  login: "asks for a Dock login",
};

/**
 * How a path is protected when that isn't as the service whose page shows
 * it, whose own protection is `here`; "" when it is.
 */
export const ownAccess = (
  path: DomainPath,
  here: DomainPath["access"] | undefined,
) => (here && path.access !== here ? asks[path.access] : "");

/** "shop.example.com/api (api) and shop.example.com/docs (docs)" */
export function takenDown(domains: readonly Domain[], service: string) {
  const names = domains
    .flatMap((d) => d.paths ?? [])
    .filter((p) => p.other_project || p.service !== service)
    .map((p) => `${p.hostname}${p.path} (${toName(p)})`);
  return names.length < 2
    ? (names[0] ?? "")
    : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
}
