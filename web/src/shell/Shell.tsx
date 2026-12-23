import { Link, Outlet, useMatch, useRouterState } from "@tanstack/react-router";
import { useLiveUpdates } from "../data/live";
import { useLogout } from "../data/mutations";
import { orgVisit } from "../data/orgVisit";
import { useSession } from "../data/queries";
import { HelpHost } from "../features/help/open";
import { QueueHost } from "../features/queue/open";
import { DrainStrip } from "../features/servers/DrainStrip";
import { Icon } from "../ui/icons";
import { Notices } from "../ui/notice";
import { PagePending } from "../ui/RouteStates";
import { NotLive } from "./NotLive";
import { PaletteProvider } from "./palette";
import {
  columnClass,
  OrgBadge,
  orgViews,
  Sidebar,
  TopBar,
  topBarClass,
  useShellMode,
} from "./Sidebar";

/**
 * Everything behind login: the side menu (a top bar on narrow screens) and
 * the page, which brings its own PageBar. One command surface, the palette
 * (Cmd+K or Search), finds pages, settings and commands; ? opens help for
 * the page, with its keys. The platform console has a menu of its own,
 * with the way back. A person whose org needs a
 * second factor (ADR 0057) or single sign-on (ADR 0058) they didn't sign
 * in with acts in none: they get their account page alone, with the way
 * back. Moving to another organization mounts the shell and its page
 * afresh.
 */
export function Shell() {
  const session = useSession();
  const visit = useMatch({
    from: "/_app/$org",
    shouldThrow: false,
    select: (m) => m.context.orgVisit,
  });
  if (session?.kind === "user" && !session.org) return <AccountOnly />;
  return <OrgShell key={visit ?? orgVisit()} />;
}

function OrgShell() {
  useLiveUpdates();
  const mode = useShellMode();
  const demo = useSession()?.demo === true;
  return (
    <PaletteProvider>
      <a
        href="#main"
        className="fixed top-2 left-2 z-50 -translate-y-16 rounded-ctl bg-fg px-3 py-1.5 text-side focus:translate-y-0"
      >
        Skip to content
      </a>
      <div className="sticky top-0 z-30">
        {demo && <DemoBar />}
        {mode === "app" && <TopBar />}
        <NotLive />
      </div>
      {mode === "console" && <DrainStrip />}
      <div className="flex min-h-[calc(100vh-var(--shell-top))] flex-col lg:flex-row">
        <Sidebar mode={mode} />
        <main id="main" className="flex min-w-0 flex-1 flex-col">
          <TwoFactorNotice />
          <div className="flex flex-1 flex-col">
            <Outlet />
          </div>
        </main>
      </div>
      <HelpHost />
      <QueueHost console={mode === "console"} />
      <Notices />
    </PaletteProvider>
  );
}

/**
 * A page still loading, inside the shell: the navigation stays and the
 * page shows its still frame (PagePending), shaped like the page by its
 * address. The org and console routes use it, so a slow page never
 * blanks the navigation.
 */
export const RoutePending = PagePending;

/**
 * The shell as it will look, while its first data loads (a cold start,
 * _app's pendingComponent): the menu's fixed rows, or the top bar on
 * narrow screens, and the page's frame. Nothing here reads a query; the
 * org is the address's slug.
 */
export function ShellPending() {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const inConsole = path === "/console" || path.startsWith("/console/");
  const [org = "", area] = path.split("/").filter(Boolean);
  const here = area ? `/$org/${area}` : "/$org";
  const badge = (
    <span className="flex items-center gap-2 p-1.5">
      <OrgBadge org={{ slug: org, name: org }} />
      <span className="font-semibold">{org}</span>
      <Icon name="chevronDown" size={12} className="text-mut" />
    </span>
  );
  return (
    <>
      {!inConsole && (
        <header className={`${topBarClass} sticky top-0 z-30`}>{badge}</header>
      )}
      <div className="flex min-h-[calc(100vh-var(--shell-top))] flex-col lg:flex-row">
        <div className={`${columnClass} ${inConsole ? "" : "max-lg:hidden"}`}>
          {inConsole ? (
            <span className="px-2 font-semibold">Platform console</span>
          ) : (
            <>
              <div className="mb-3">{badge}</div>
              {orgViews.map(([to, label, icon]) => (
                <Link
                  key={to}
                  to={to}
                  params={{ org }}
                  activeOptions={{ exact: true }}
                  aria-current={to === here ? "page" : undefined}
                  className="nav-row"
                >
                  <Icon name={icon} className="text-mut" />
                  {label}
                </Link>
              ))}
            </>
          )}
        </div>
        <main id="main" className="flex min-w-0 flex-1 flex-col">
          <PagePending />
        </main>
      </div>
    </>
  );
}

/**
 * The public demo's strip (ADR 0100), above every page: that it's
 * view-only, and where to get Dock. A fixed 30px, which index.css
 * counts in --shell-top through the `demo-bar` class.
 */
function DemoBar() {
  return (
    <p className="demo-bar flex h-[30px] items-center gap-4 overflow-hidden border-b border-line bg-page px-4 text-xs whitespace-nowrap text-sec">
      <span className="font-semibold text-fg">Demo</span>
      <span className="min-w-0 truncate">
        View-only, with a sample company's data.
      </span>
      <a
        href="https://dock.nordtempo.com/docs/install"
        className="ml-auto inline-flex min-h-[24px] items-center text-fg underline underline-offset-[3px]"
      >
        <span className="hidden sm:inline">Install Dock on your server</span>
        <span className="sm:hidden">Install Dock</span>
      </a>
    </p>
  );
}

function TwoFactorNotice() {
  const needs = useSession()?.two_factor_required;
  if (!needs) return null;
  return (
    <div
      role="status"
      className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-warn-edge bg-stage-bg px-5 py-2 text-xs"
    >
      <span className="text-warn">Two-factor sign-in required</span>
      <span className="min-w-0 flex-1 text-warn-text">{needs}.</span>
      <Link to="/account" className="text-warn-text underline">
        Your account
      </Link>
    </div>
  );
}

function AccountOnly() {
  const logout = useLogout();
  return (
    <main id="main" className="flex min-h-screen flex-col">
      <TwoFactorNotice />
      <div className="flex flex-1 flex-col">
        <Outlet />
      </div>
      <div className="mx-auto w-full max-w-page px-4 pb-6 sm:px-7">
        <button
          type="button"
          className="btn"
          disabled={logout.isPending}
          onClick={() => logout.mutate()}
        >
          Log out
        </button>
      </div>
    </main>
  );
}
