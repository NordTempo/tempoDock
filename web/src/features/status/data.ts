import { queryOptions } from "@tanstack/react-query";
import { api, body, list } from "../../api/client";
import type { components } from "../../api/schema";
import type { State } from "../../ui/status";

// The organization's public status pages (ADR 0073). What a page says is

type Schema = components["schemas"];
type PageSchema = Schema["StatusPage"];
type ComponentSchema = Schema["StatusComponent"];

/** A component, with the lists the API may send as null as arrays. */
export type StatusComponent = Omit<ComponentSchema, "days" | "sources"> & {
  days: NonNullable<ComponentSchema["days"]>;
  sources: NonNullable<ComponentSchema["sources"]>;
};
type IncidentSchema = Schema["StatusIncident"];
/** An incident, with the lists the API may send as null as arrays. */
export type StatusIncident = Omit<IncidentSchema, "components" | "updates"> & {
  components: StatusImpact[];
  updates: NonNullable<IncidentSchema["updates"]>;
};
export type StatusImpact = Schema["StatusImpact"];
export type IncidentState = IncidentSchema["state"];
/** The states an update may post. */
export type PostState = Schema["PostIncidentUpdateRequest"]["state"];
type HostnameSchema = Schema["StatusHostname"];
type StatusHostname = Omit<HostnameSchema, "records"> & {
  records: NonNullable<HostnameSchema["records"]>;
};
/** A page with its components, incidents and custom hostname. */
export type StatusPage = Omit<
  PageSchema,
  "components" | "incidents" | "hostname"
> & {
  components: StatusComponent[];
  incidents: StatusIncident[];
  hostname?: StatusHostname;
};
export type StatusComponentInput = Schema["StatusComponentInput"];
export type StatusSourceRef = Schema["StatusSourceRef"];
export type ComponentStatus = PageSchema["status"];

/** The query keys of status pages, for reading and invalidating them. */
export const statusKeys = {
  all: ["status-pages"],
  hooks: (slug: string) => ["status-pages", "hooks", slug],
  list: ["status-pages", "list"],
  page: (slug: string) => ["status-pages", "page", slug],
  sources: ["status-pages", "sources"],
  outside: ["status-pages", "outside"],
};

/** An organization's outside uptime check (ADR 0055), its lists as arrays. */
export type OutsideCheck = Omit<
  Schema["UptimeCheck"],
  "used_by" | "series" | "history"
> & {
  used_by: NonNullable<Schema["UptimeCheck"]["used_by"]>;
  series: NonNullable<Schema["UptimeCheck"]["series"]>;
  history: NonNullable<Schema["UptimeCheck"]["history"]>;
};

/** An outside check from the API, its missing lists empty. */
export const toOutside = (c: Schema["UptimeCheck"]): OutsideCheck => ({
  ...c,
  used_by: c.used_by ?? [],
  series: c.series ?? [],
  history: c.history ?? [],
});

/** An incident from the API, its missing lists empty. */
export const toIncident = (i: IncidentSchema): StatusIncident => ({
  ...i,
  components: i.components ?? [],
  updates: i.updates ?? [],
});

/** A status page from the API, its missing lists empty. */
export const toPage = (p: PageSchema): StatusPage => ({
  ...p,
  components: (p.components ?? []).map((c) => ({
    ...c,
    days: c.days ?? [],
    sources: c.sources ?? [],
  })),
  incidents: (p.incidents ?? []).map(toIncident),
  hostname: p.hostname
    ? { ...p.hostname, records: p.hostname.records ?? [] }
    : undefined,
});

export const statusQueries = {
  list: () =>
    queryOptions({
      queryKey: statusKeys.list,
      queryFn: () => list(api.GET("/api/v1/status-pages")),
    }),
  page: (slug: string) =>
    queryOptions({
      queryKey: statusKeys.page(slug),
      queryFn: () =>
        body(
          api.GET("/api/v1/status-pages/{page}", {
            params: { path: { page: slug } },
          }),
        ).then(toPage),
    }),
  /** A page's update hooks (admins). */
  hooks: (slug: string) =>
    queryOptions({
      queryKey: statusKeys.hooks(slug),
      queryFn: () =>
        list(
          api.GET("/api/v1/status-pages/{page}/hooks", {
            params: { path: { page: slug } },
          }),
        ),
    }),
  /** What components may be built from: services and their checks. */
  sources: () =>
    queryOptions({
      queryKey: statusKeys.sources,
      queryFn: () =>
        list(api.GET("/api/v1/status-sources")).then((rows) =>
          rows.map((r) => ({ ...r, checks: r.checks ?? [] })),
        ),
    }),
  /**
   * The organization's checks of sites outside Dock, for components. In
   * the pages' subtree, so uptime events refetch it (data/live.ts).
   */
  outside: () =>
    queryOptions({
      queryKey: statusKeys.outside,
      queryFn: () =>
        list(api.GET("/api/v1/outside-uptime-checks")).then((rows) =>
          rows.map(toOutside),
        ),
    }),
};

/** A page's components as the list the API takes back. */
export const toInputs = (p: StatusPage): StatusComponentInput[] =>
  p.components.map((c) => ({
    id: c.id,
    name: c.name,
    group: c.group,
    description: c.description,
    auto: c.auto,
    sources: c.sources.map(({ service, check }) =>
      check ? { check } : { service },
    ),
  }));

/** How a status reads in the editor: the words and a tinted state. */
export const statusState: Record<ComponentStatus, State> = {
  operational: { tone: "ok", glyph: "●", label: "operational" },
  idle: { tone: "info", glyph: "◌", label: "idle" },
  maintenance: { tone: "info", glyph: "◐", label: "maintenance" },
  degraded: { tone: "warn", glyph: "▲", label: "degraded" },
  partial_outage: { tone: "warn", glyph: "▲", label: "partial outage" },
  major_outage: { tone: "fail", glyph: "✕", label: "major outage" },
};

/** A page's publishing as a state: the Status pages list and Overview. */
export const publishState = (published: boolean): State =>
  published
    ? { tone: "ok", glyph: "●", label: "published" }
    : { tone: "mut", glyph: "○", label: "unpublished" };

/** How an incident's state reads in the editor. */
export const incidentState: Record<IncidentState, State> = {
  draft: { tone: "mut", glyph: "○", label: "draft" },
  investigating: { tone: "warn", glyph: "▲", label: "investigating" },
  identified: { tone: "warn", glyph: "▲", label: "identified" },
  monitoring: { tone: "info", glyph: "◐", label: "monitoring" },
  resolved: { tone: "ok", glyph: "●", label: "resolved" },
  scheduled: { tone: "info", glyph: "○", label: "scheduled" },
  in_progress: { tone: "info", glyph: "◐", label: "in progress" },
  completed: { tone: "ok", glyph: "●", label: "completed" },
  cancelled: { tone: "mut", glyph: "○", label: "cancelled" },
};

/** The impacts an incident may have on a component, mildest first. */
export const impacts = [
  "degraded",
  "partial_outage",
  "major_outage",
] as const satisfies StatusImpact["impact"][];

export type StatusHook = Schema["StatusHook"];
