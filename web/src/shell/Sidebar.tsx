import {
  Link,
  useMatches,
  useNavigate,
  useRouterState,
} from "@tanstack/react-router";
import { Fragment, lazy, type ReactNode, Suspense, useState } from "react";
import { useLogout } from "../data/mutations";
import { useOrgs, useSeesPlatform, useSession } from "../data/queries";
import type { Org } from "../data/types";
import {
  type Alert,
  useOrgOpenAlerts,
  usePlatformOpenAlerts,
} from "../features/alerts/data";
import {
  type ConsoleEntry,
  consoleEntryOf,
  consoleNav,
} from "../features/console/nav";
import { openCreate } from "../features/create/open";
import { useErrorChanges } from "../features/errors/data";
import { closeHelp, openHelp, useHelpOpen } from "../features/help/open";
import { ConsoleDeploys, DeployCount } from "../features/queue/open";
import { useUpdateNote } from "../features/update/data";
import { Icon, type IconName } from "../ui/icons";
import { Menu, menuItem } from "../ui/kit";
import { modKey } from "./keys";
import { useCurrentContext, useOrg } from "./location";
import { usePalette } from "./palette";
import { isScoped, ScopeRow, useProjectScope } from "./scope";

const ServiceNav = lazy(() => import("../features/service/ServiceNav"));

/**
 * Which menu a page gets: the organization's (every page of it, its
 * settings included), or the platform console (operators: every page
 * under /console).
 */
export type ShellMode = "app" | "console";

export const useShellMode = (): ShellMode =>
  useMatches({
    select: (matches) =>
      matches.some((m) => m.routeId === "/_app/console") ? "console" : "app",
  });

/**
 * The menu down the left on wide screens, in view while the page
 * scrolls: the organization's (OrgNav), on a service's pages the service's
 * (ServiceNav), or the console's. On narrow ones TopBar stands in for the
 * first two, and the console's folds above
 * the page.
 */
export function Sidebar({ mode }: { mode: ShellMode }) {
  const [open, setOpen] = useState(false);
  const path = useRouterState({ select: (s) => s.location.pathname });
  const [foldedAt, setFoldedAt] = useState(path);
  if (foldedAt !== path) {
    setFoldedAt(path);
    setOpen(false);
  }
  const { project, environment, service } = useCurrentContext();
  if (mode === "app") {
    const inService = project && environment && service;
    return (
      <nav
        aria-label={inService ? "Service" : "Organization"}
        className={`${columnClass} max-lg:hidden`}
      >
        {inService ? (
          <>
            <Suspense>
              <ServiceNav serviceRef={{ project, environment, service }} />
            </Suspense>
            <div className="min-h-4 flex-1" />
            <Foot />
          </>
        ) : (
          <OrgNav />
        )}
      </nav>
    );
  }
  return (
    <nav aria-label="Platform" className={columnClass}>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="nav-row lg:hidden"
      >
        <Icon name="list" className="text-mut" />
        Console pages
      </button>
      <div
        className={`${open ? "flex" : "hidden"} flex-1 flex-col gap-0.5 *:shrink-0 lg:flex`}
      >
        <ConsoleNav />
      </div>
    </nav>
  );
}

/**
 * The left column's box: 224px on wide screens, a strip above the page
 * on narrow ones. It sits over the page's sticky bars so that its menus
 * do too. The shell's loading frame (ShellPending) uses it as well, so
 * the column doesn't move on load.
 */
export const columnClass =
  "flex flex-col gap-0.5 border-b border-line bg-side px-2.5 py-3 *:shrink-0 lg:sticky lg:top-(--shell-top) lg:z-20 lg:h-[calc(100vh-var(--shell-top))] lg:w-[224px] lg:flex-none lg:overflow-y-auto lg:border-r lg:border-b-0";

/**
 * Whether the page is in Projects: the Projects page (`/$org`) or any
 * page inside a project. Those mark Projects in the navigation.
 */
const useInProjects = () =>
  useMatches({
    select: (ms) =>
      ms.some(
        (m) =>
          m.routeId === "/_app/$org/" ||
          m.routeId.startsWith("/_app/$org/$project"),
      ),
  });

/**
 * The organization's menu: the switcher, its views (under Projects the
 * one the page is about, ScopeRow), and at the foot what deploys, search,
 * the Inbox, Settings and the account.
 */
function OrgNav() {
  return (
    <>
      <div className="mb-3">
        <OrgSwitcher />
      </div>
      {orgViews.map(([to, label, icon]) => (
        <Fragment key={to}>
          <NavLink to={to} icon={icon}>
            <span className="flex-1">{label}</span>
            {to === "/$org/errors" && <ErrorCount />}
          </NavLink>
          {to === "/$org" && <ScopeRow />}
        </Fragment>
      ))}
      <div className="min-h-4 flex-1" />
      <Foot>
        <NavLink to="/$org/settings" icon="gear">
          Settings
        </NavLink>
      </Foot>
    </>
  );
}

/** The foot of the menu: what deploys, search, the Inbox, `children` and the account. */
function Foot({ children }: { children?: ReactNode }) {
  const openPalette = usePalette();
  return (
    <>
      <DeployCount row />
      <button type="button" onClick={() => openPalette()} className="nav-row">
        <Icon name="search" className="text-mut" />
        <span className="flex-1 text-left">Search</span>
        <kbd>{modKey.trim()}K</kbd>
      </button>
      <NavLink to="/$org/inbox" icon="bell">
        <span className="flex-1">Inbox</span>
        <InboxCount />
      </NavLink>
      {children}
      <AccountMenu row />
    </>
  );
}

type OrgPage = (typeof orgViews)[number][0] | "/$org/inbox" | "/$org/settings";

/** What a link to one of the organization's pages needs: the project follows along. */
function useOrgLink(to: OrgPage) {
  const org = useOrg();
  const inProjects = useInProjects();
  const project = useProjectScope()?.project;
  return {
    to,
    params: { org },
    search: isScoped(to) ? { project } : {},
    activeOptions: { exact: to === "/$org", includeSearch: false },
    ...(to === "/$org" && inProjects && { "aria-current": "page" as const }),
  };
}

function NavLink({
  to,
  icon,
  children,
}: {
  to: OrgPage;
  icon: IconName;
  children: ReactNode;
}) {
  return (
    <Link {...useOrgLink(to)} className="nav-row">
      <Icon name={icon} className="text-mut" />
      {children}
    </Link>
  );
}

/**
 * What stands in for the side menu on narrow screens: the switcher, the
 * organization's views as a menu, search, Inbox, Settings and the
 * account.
 */
export function TopBar() {
  const openPalette = usePalette();
  return (
    <header className={topBarClass}>
      <OrgSwitcher />
      <ViewsMenu />
      <span className="flex-1" />
      <button
        type="button"
        onClick={() => openPalette()}
        className="flex min-h-[28px] items-center gap-2 rounded-ctl border border-line px-2.5 text-mut hover:border-edge hover:text-sec"
      >
        <Icon name="search" />
        <span className="sr-only sm:not-sr-only">Search</span>
        <kbd className="hidden sm:inline">{modKey.trim()}K</kbd>
      </button>
      <DeployCount />
      <TopLink to="/$org/inbox">
        Inbox <InboxCount />
      </TopLink>
      <TopLink to="/$org/settings">Settings</TopLink>
      <HelpButton />
      <AccountMenu />
    </header>
  );
}

/**
 * The top bar's box and its links' look, shared with the shell's loading
 * frame (ShellPending) so the bar doesn't move when the shell arrives.
 */
export const topBarClass =
  "app-shell flex h-[52px] items-center gap-1 border-b border-line bg-side px-3 whitespace-nowrap lg:hidden";
export const topLinkClass =
  "flex min-h-[28px] items-center gap-1.5 rounded-ctl px-2 text-mut hover:text-fg aria-[current=page]:bg-sel aria-[current=page]:text-fg sm:px-2.5";

/** The organization's views, in the menu's order. */
export const orgViews = [
  ["/$org", "Projects", "grid"],
  ["/$org/errors", "Errors", "alert"],
  ["/$org/analytics", "Analytics", "bars"],
  ["/$org/images", "Images", "box"],
  ["/$org/status", "Status pages", "activity"],
  ["/$org/activity", "Activity", "history"],
] as const satisfies readonly (readonly [string, string, IconName])[];

function ViewsMenu() {
  const org = useOrg();
  const navigate = useNavigate();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const inProjects = useInProjects();
  const project = useProjectScope()?.project;
  const view = path.split("/")[2];
  const here = orgViews.find(([to]) =>
    to === "/$org" ? inProjects : view === to.split("/")[2],
  )?.[1];
  return (
    <Menu
      label="Organization views"
      button={
        <span className="flex min-h-[28px] items-center gap-1.5 rounded-ctl px-2 text-fg">
          {here ?? "Go to"}{" "}
          <Icon name="chevronDown" size={12} className="text-mut" />
        </span>
      }
    >
      {(close) =>
        [...orgViews, ["/$org/help", "Help"] as const].map(([to, label]) => (
          <button
            key={to}
            type="button"
            role="menuitem"
            aria-current={label === here ? "page" : undefined}
            className={menuItem}
            onClick={() => {
              close();
              navigate({
                to,
                params: { org },
                search: isScoped(to) ? { project } : {},
              });
            }}
          >
            {label}
            {to === "/$org/errors" && <ErrorCount />}
          </button>
        ))
      }
    </Menu>
  );
}

function TopLink({ to, children }: { to: OrgPage; children: ReactNode }) {
  return (
    <Link {...useOrgLink(to)} className={topLinkClass}>
      {children}
    </Link>
  );
}

function HelpButton() {
  const open = useHelpOpen();
  return (
    <button
      type="button"
      aria-label="Help"
      aria-expanded={open}
      title="Help (?)"
      onClick={() => (open ? closeHelp() : openHelp())}
      className="hidden min-h-[28px] items-center rounded-ctl px-2.5 text-mut hover:text-fg aria-expanded:bg-sel aria-expanded:text-fg sm:flex"
    >
      <span aria-hidden>?</span>
    </button>
  );
}

const badgeColours = ["bg-fg", "bg-info", "bg-ok", "bg-warn"];

/**
 * An organization's badge: its initial, in a colour of its own. Only the
 * slug and name are read, so the loading frame draws it from the address.
 */
export function OrgBadge({ org }: { org: Pick<Org, "slug" | "name"> }) {
  let h = 0;
  for (const c of org.slug) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  return (
    <span
      aria-hidden
      data-letter={(org.name || org.slug).charAt(0).toUpperCase()}
      className={`grid size-5 flex-none place-items-center rounded-ctl text-2xs font-semibold text-side before:content-[attr(data-letter)] ${badgeColours[h % badgeColours.length]}`}
    />
  );
}

/**
 * The organization switcher (ADR 0027): the org the page acts in, your
 * others with your role in each, a new one, and signing out.
 */
function OrgSwitcher() {
  const operator = useSeesPlatform();
  const orgs = useOrgs();
  const slug = useOrg();
  const navigate = useNavigate();
  const current = orgs.find((o) => o.slug === slug) ?? orgs[0];
  return (
    <div className="flex items-center gap-1.5">
      <Menu
        label={`Organization: ${current?.name ?? "none"}`}
        className="min-w-0 flex-1"
        button={
          <span className="flex min-w-0 flex-1 items-center gap-2 rounded-ctl p-1.5 hover:bg-panel">
            {current && <OrgBadge org={current} />}
            <span className="hidden truncate font-semibold sm:inline">
              {current?.name ?? "No organization"}
            </span>
            <Icon name="chevronDown" size={12} className="text-mut" />
          </span>
        }
      >
        {(close) => (
          <>
            <div
              role="presentation"
              className="px-2.5 pt-1 pb-0.5 text-2xs text-faint"
            >
              Organizations
            </div>
            {orgs.map((o) => (
              <button
                key={o.slug}
                type="button"
                className={menuItem}
                role="menuitem"
                aria-current={o.slug === current?.slug ? "page" : undefined}
                onClick={() => {
                  close();
                  navigate({ to: "/$org", params: { org: o.slug } });
                }}
              >
                <OrgBadge org={o} />
                <span className="min-w-0 flex-1 truncate">{o.name}</span>
                <span className="text-2xs text-faint">{o.role}</span>
                <span className="w-3 text-fg">
                  {o.slug === current?.slug ? "✓" : ""}
                </span>
              </button>
            ))}
            <button
              type="button"
              className={menuItem}
              role="menuitem"
              title="dock org create"
              onClick={() => {
                close();
                openCreate({ kind: "org" });
              }}
            >
              <Icon name="plus" className="text-mut" /> New organization
            </button>
            {operator && (
              <>
                <hr className="my-1 border-0 border-t border-line" />
                <button
                  type="button"
                  className={menuItem}
                  role="menuitem"
                  onClick={() => {
                    close();
                    navigate({ to: "/console" });
                  }}
                >
                  <Icon name="console" className="text-warn" /> Platform console
                  <span className="ml-auto">
                    <PlatformAlertCount />
                  </span>
                </button>
              </>
            )}
          </>
        )}
      </Menu>
    </div>
  );
}

function Me() {
  const session = useSession();
  const logout = useLogout();
  if (!session) return null;
  return (
    <div className="flex items-center gap-1">
      <Link
        to="/account"
        title="Your account"
        activeProps={{ "aria-current": "page" }}
        className="nav-row min-w-0 flex-1 gap-2.5 py-1"
      >
        <span className="grid size-6 flex-none place-items-center rounded-full bg-edge text-2xs font-semibold">
          {session.name.slice(0, 1).toUpperCase()}
        </span>
        <span className="min-w-0 flex-1">
          <span className="block truncate">
            {session.email ?? session.name}
          </span>
          <span className="block text-2xs text-faint">
            {session.kind === "token" ? "token, " : ""}
            {session.scope}
            {session.project &&
              ` on ${session.project}${session.environment ? `/${session.environment}` : ""}`}
          </span>
        </span>
      </Link>
      <button
        type="button"
        className="lnk flex-none px-1.5"
        disabled={logout.isPending}
        onClick={() => logout.mutate()}
      >
        Log out
      </button>
    </div>
  );
}

/** Your account, Help and Log out; `row` for the side menu, named. */
function AccountMenu({ row }: { row?: boolean }) {
  const session = useSession();
  const logout = useLogout();
  const navigate = useNavigate();
  if (!session) return null;
  return (
    <Menu
      label={row ? `Account: ${session.name}` : "Account"}
      right={!row}
      button={
        <span
          className={row ? "nav-row w-full" : ""}
          title={session.email ?? session.name}
        >
          <span
            aria-hidden
            data-letter={session.name.slice(0, 1).toUpperCase()}
            className={`grid flex-none place-items-center rounded-full bg-edge font-semibold before:content-[attr(data-letter)] ${row ? "size-[18px] text-tag" : "size-7 text-2xs"}`}
          />
          {row && <span className="truncate">{session.name}</span>}
        </span>
      }
    >
      {(close) => (
        <>
          <div role="presentation" className="px-2.5 pt-1 pb-1.5">
            <span className="block truncate">
              {session.email ?? session.name}
            </span>
            <span className="block text-2xs text-faint">
              {session.kind === "token" ? "token, " : ""}
              {session.scope}
            </span>
          </div>
          <button
            type="button"
            role="menuitem"
            className={menuItem}
            onClick={() => {
              close();
              navigate({ to: "/account" });
            }}
          >
            <Icon name="users" className="text-mut" /> Your account
          </button>
          <button
            type="button"
            role="menuitem"
            className={menuItem}
            onClick={() => {
              close();
              openHelp();
            }}
          >
            <Icon name="help" className="text-mut" /> Help
          </button>
          <hr className="my-1 border-0 border-t border-line" />
          <button
            type="button"
            role="menuitem"
            className={menuItem}
            disabled={logout.isPending}
            onClick={() => logout.mutate()}
          >
            <Icon name="logout" className="text-mut" /> Log out
          </button>
        </>
      )}
    </Menu>
  );
}

/** How many errors changed since you looked, after Errors in the nav. */
function ErrorCount() {
  const n = useErrorChanges();
  if (!n) return null;
  return (
    <span className="ml-1 text-2xs text-fail">
      <span className="sr-only">, </span>
      {n}
      <span className="sr-only"> changed</span>
    </span>
  );
}

function InboxCount() {
  return <OpenAlertCount open={useOrgOpenAlerts()} bare />;
}

function UpdateBadge() {
  const st = useUpdateNote();
  if (st?.running) return <span className="text-2xs text-prog">updating</span>;
  if (!st?.available) return null;
  return (
    <span className="font-mono text-2xs text-warn">
      {st.latest}
      <span className="sr-only"> available</span>
    </span>
  );
}

function PlatformAlertCount() {
  return <OpenAlertCount open={usePlatformOpenAlerts()} />;
}

function OpenAlertCount({ open, bare }: { open: Alert[]; bare?: boolean }) {
  if (open.length === 0) return null;
  const critical = open.some((a) => a.severity === "critical");
  return (
    <span className={`text-2xs ${critical ? "text-fail" : "text-warn"}`}>
      {open.length}
      {bare ? (
        <span className="sr-only"> waiting</span>
      ) : (
        ` ${open.length === 1 ? "alert" : "alerts"}`
      )}
    </span>
  );
}

/**
 * The platform console's menu (ADR 0099): the way back to projects, its
 * nine entries by job (features/console/nav.ts), each marked on any of its
 * pages, and Updates by the account at the foot. Only operators reach it.
 */
function ConsoleNav() {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const here = consoleEntryOf(path);
  const entries = consoleNav.filter((e) => e.label !== "Updates");
  const updates = consoleNav.find((e) => e.label === "Updates");
  return (
    <>
      {/* In place of the organization: the console has none (ADR 0062). */}
      <Link to="/" preload={false} className="nav-row">
        <span aria-hidden className="w-[14px] text-center text-mut">
          ←
        </span>
        Projects
      </Link>
      <span className="mt-3 mb-1 px-2 font-semibold">Platform console</span>
      {entries.map((e) => (
        <ConsoleLink key={e.label} entry={e} current={e === here}>
          {e.label === "Alerts" ? (
            <>
              <span className="flex-1">Alerts</span>
              <PlatformAlertCount />
            </>
          ) : (
            e.label
          )}
        </ConsoleLink>
      ))}
      <ConsoleDeploys className="nav-row w-full aria-expanded:bg-sel aria-expanded:text-fg" />
      <div className="min-h-2 flex-1" />
      {updates && (
        <ConsoleLink entry={updates} current={updates === here}>
          <span className="flex-1">Updates</span>
          <UpdateBadge />
        </ConsoleLink>
      )}
      <Me />
    </>
  );
}

function ConsoleLink({
  entry,
  current,
  children,
}: {
  entry: ConsoleEntry;
  current: boolean;
  children: ReactNode;
}) {
  return (
    <Link
      to={entry.pages[0].to}
      className="nav-row"
      activeOptions={{ exact: true }}
      aria-current={current ? "page" : undefined}
    >
      <Icon name={entry.icon} className="text-mut" />
      {children}
    </Link>
  );
}
