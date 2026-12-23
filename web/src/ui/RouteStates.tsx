import {
  isCancelledError,
  useQueryClient,
  useQueryErrorResetBoundary,
} from "@tanstack/react-query";
import {
  type ErrorComponentProps,
  Link,
  useRouter,
  useRouterState,
} from "@tanstack/react-router";
import { Fragment } from "react";
import { liveStatus, reconnectLive } from "../data/liveStatus";
import { serviceTabs } from "../features/service/tabs";
import { ErrorBlock } from "./ErrorBlock";
import { useMountEffect } from "./hooks";
import { PathBar, Slash } from "./PathBar";

const orgPages: Record<string, string> = {
  activity: "Activity",
  alerts: "Alerts",
  analytics: "Analytics",
  audit: "Activity",
  databases: "Databases",
  errors: "Errors",
  help: "Help",
  images: "Images",
  inbox: "Inbox",
  requests: "Requests",
  settings: "Settings",
  status: "Status pages",
};

const settingsTitles: Record<string, string> = {
  general: "General",
  variables: "Variables",
  environments: "Environments",
  members: "Members",
  groups: "Groups",
  roles: "Roles",
  agents: "Agent rules",
  tokens: "Tokens",
  alerts: "Alerts",
  github: "GitHub",
  cloudflare: "Cloudflare",
  dns: "DNS",
  registries: "Registries",
  "data-access": "Data access",
  analytics: "Analytics defaults",
  archived: "Archived projects",
};

type Crumb = { label: string; href: string };

function crumbsFor(path: string, projects: string[]): Crumb[] {
  const parts = path.split("/").filter(Boolean);
  const [first, second, third] = parts;
  if (first === "console") {
    return second === "servers" && third
      ? [{ label: "Servers", href: "/console/servers" }]
      : [];
  }
  if (!first || !second || first === "account") return [];
  const area = orgPages[second];
  if (area) {
    return third ? [{ label: area, href: `/${first}/${second}` }] : [];
  }
  return third && projects.includes(second)
    ? [{ label: second, href: `/${first}/${second}` }]
    : [];
}

function Bar({ title }: { title: string }) {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const projects =
    useQueryClient()
      .getQueryData<{ name: string }[]>(["projects"])
      ?.map((p) => p.name) ?? [];
  const crumbs = crumbsFor(path, projects);
  return (
    <header className="page-bar sticky top-(--shell-top) z-10 flex min-h-[64px] bg-page">
      <div className="mx-auto flex w-full max-w-page items-center px-4 py-2.5 sm:px-7">
        <div className="flex min-w-0 flex-col">
          {crumbs.length > 0 ? (
            <nav
              aria-label="Breadcrumb"
              className="flex items-center gap-1.5 text-xs text-mut"
            >
              {crumbs.map((c, i) => (
                <span key={c.href} className="flex items-center gap-1.5">
                  {i > 0 && (
                    <span aria-hidden className="text-faint">
                      /
                    </span>
                  )}
                  <Link to={c.href} className="hover:text-fg">
                    {c.label}
                  </Link>
                </span>
              ))}
            </nav>
          ) : (
            <span aria-hidden className="h-[18px]" />
          )}
          <h1 className="text-2xl leading-7 font-semibold tracking-[-0.01em]">
            {title}
          </h1>
        </div>
      </div>
    </header>
  );
}

const Stub = ({ w, h = "h-[10px]" }: { w: string; h?: string }) => (
  <span aria-hidden className={`block rounded-tag bg-dash ${h} ${w}`} />
);

function shapeOf(path: string): {
  title?: string;
  /** The names a PathBar shows, inside a project. */
  names?: [string, ...string[]];
  /** Whether it is a project's Services, one environment open or none. */
  services?: boolean;
  service?: {
    org: string;
    project: string;
    environment: string;
    service: string;
  };
} {
  const [org, second, third, fourth] = path.split("/").filter(Boolean);
  if (!org || org === "console" || org === "account") return {};
  if (!second) return { title: "Projects" };
  const area = orgPages[second];
  if (second === "settings" && third)
    return { title: settingsTitles[third] ?? area };
  if (area) return !third ? { title: area } : {};
  if (!third || !fourth)
    return {
      names: [second],
      services: third !== "compare" && third !== "settings",
    };
  return {
    names: [second, fourth, third],
    service: { org, project: second, environment: third, service: fourth },
  };
}

const pendingTabs = serviceTabs.filter(({ label }) => label !== "Data");

/**
 * A page's frame while it loads, still (no shimmer), shaped by its
 * address so nothing jumps when it arrives: its title, or inside a project
 * its PathBar, with the names the address gives, then a table's rows and a
 * plain "Loading…". The shell's loading frame (ShellPending) and a slow
 * page inside the shell (RoutePending) both show it.
 */
export function PagePending() {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const activity = useRouterState({
    select: (s) => "tab" in s.location.search,
  });
  const [org = ""] = path.split("/").filter(Boolean);
  const { title, names, services, service } = shapeOf(path);
  return (
    <div aria-busy="true" className="flex flex-1 flex-col">
      {names ? (
        <PathBar
          path={names.map((name, i) => (
            <Fragment key={`${i} ${name}`}>
              {i > 0 && <Slash />}
              <span className="px-1.5 first:pl-0">{name}</span>
            </Fragment>
          ))}
          label={service ? "Service" : "Project"}
          tabs={
            !service ? (
              <>
                <Link
                  to="/$org/$project"
                  params={{ org, project: names[0] }}
                  activeOptions={{ exact: true }}
                  aria-current={services && !activity ? "page" : undefined}
                >
                  Services
                </Link>
                <Link
                  to="/$org/$project"
                  params={{ org, project: names[0] }}
                  search={{ tab: "activity" }}
                  activeOptions={{ exact: true }}
                >
                  Activity
                </Link>
                <Link
                  to="/$org/$project/settings"
                  params={{ org, project: names[0] }}
                >
                  Settings
                </Link>
              </>
            ) : (
              pendingTabs.map(({ to, label }) => (
                <Link
                  key={to}
                  to={to}
                  params={service}
                  activeOptions={{
                    exact: label === "Overview",
                    includeSearch: false,
                  }}
                >
                  {label}
                </Link>
              ))
            )
          }
        />
      ) : (
        <div className="sticky top-(--shell-top) z-10 flex min-h-[64px] bg-page">
          <div className="mx-auto flex w-full max-w-page flex-col px-4 py-2.5 sm:px-7">
            <span aria-hidden className="h-[18px]" />
            {title ? (
              <span className="text-2xl leading-7 font-semibold tracking-[-0.01em]">
                {title}
              </span>
            ) : (
              <span className="flex h-7 items-center">
                <Stub w="w-48" h="h-[16px]" />
              </span>
            )}
          </div>
        </div>
      )}
      <div className="mx-auto flex w-full max-w-page flex-col gap-3 px-4 pt-6 sm:px-7">
        <p role="status" className="text-xs text-mut">
          Loading…
        </p>
        <div className="flex flex-col border-t border-line">
          {[0, 1, 2, 3].map((i) => (
            <div key={i} className="flex gap-6 border-b border-line py-3">
              <Stub w="w-28" />
              <Stub w="w-20" />
              <Stub w="w-48" />
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}

type Missing = {
  kind?: "project" | "environment" | "service";
  name: string;
  where?: string;
  up: string[];
};

function missingFor(parts: string[], projects: string[]): Missing {
  const [first = "", second, third, fourth] = parts;
  const generic = { name: parts.at(-1) ?? "", up: parts.slice(0, -1) };
  if (first === "console" || first === "account" || !second) return generic;
  if (orgPages[second]) return generic;
  if (parts.length === 2 || (projects.length && !projects.includes(second)))
    return { kind: "project", name: second, up: [first] };
  if (parts.length === 3 && third)
    return {
      kind: "environment",
      name: third,
      where: second,
      up: [first, second],
    };
  if (parts.length === 4 && third && fourth)
    return {
      kind: "service",
      name: fourth,
      where: `${second}/${third}`,
      up: [first, second, third],
    };
  return generic;
}

/**
 * A page that isn't there, in place of the page so the sidebar stays: the
 * routes' loaders throw notFound at the org (or console) route, which
 * renders this in the shell. The header keeps where the address points;
 * the page names what is missing (a project, an environment, a service
 * when the address says) and links one level up, where what's there can
 * be seen.
 */
export function NotFound() {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const projects =
    useQueryClient()
      .getQueryData<{ name: string }[]>(["projects"])
      ?.map((p) => p.name) ?? [];
  const parts = path.split("/").filter(Boolean);
  const m = missingFor(parts, projects);
  const up = `/${m.up.join("/")}`;
  const upName =
    m.up.length === 1 && m.up[0] !== "console" && m.up[0] !== "account"
      ? "projects"
      : (m.up.at(-1) ?? "projects");
  return (
    <>
      <Bar title="Not found" />
      <div
        data-not-found
        className="mx-auto flex w-full max-w-page flex-col items-start gap-2 px-4 py-8 sm:px-7"
      >
        <p className="text-md">
          {m.kind ? (
            <>
              No {m.kind} called <b className="font-mono">{m.name}</b>
              {m.where && (
                <>
                  {" in "}
                  <span className="font-mono">{m.where}</span>
                </>
              )}
              .
            </>
          ) : (
            <>
              There's nothing called <b className="font-mono">{m.name}</b> here.
            </>
          )}
        </p>
        <p className="text-mut">
          It may have been renamed, archived or removed, or the link has a typo.
          {m.kind === "project" && " Archived projects are listed in Settings."}
        </p>
        <div className="mt-2 flex gap-2">
          <a href={up} className="btn pri">
            Go to {upName}
          </a>
          {m.up.length > 1 && (
            <Link to="/" className="btn">
              Go to overview
            </Link>
          )}
        </div>
      </div>
    </>
  );
}

function Reload() {
  const router = useRouter();
  useMountEffect(() => void router.invalidate());
  return <Bar title="Loading…" />;
}

/**
 * A route that failed to load, in place of the page so the sidebar stays
 * usable. Try again refetches the failed queries and reruns the loaders,
 * and reopens the live stream if it gave up meanwhile. A 404 from the API
 * is the same as an address with no page. A query dropped while the page
 * loaded it (the cache is cleared when the organization changes) didn't
 * fail: the page loads again at once.
 */
export function RouteError({ error, reset }: ErrorComponentProps) {
  const router = useRouter();
  const queries = useQueryErrorResetBoundary();
  if (isCancelledError(error)) return <Reload />;
  if (
    typeof error === "object" &&
    error &&
    "status" in error &&
    error.status === 404
  ) {
    return <NotFound />;
  }
  return (
    <>
      <Bar title="This page didn't load" />
      <div className="mx-auto flex w-full max-w-page flex-col gap-1 px-4 py-8 sm:px-7">
        <ErrorBlock
          error={error}
          onRetry={() => {
            queries.reset();
            if (liveStatus() === "closed") reconnectLive();
            reset();
            void router.invalidate();
          }}
        />
      </div>
    </>
  );
}
