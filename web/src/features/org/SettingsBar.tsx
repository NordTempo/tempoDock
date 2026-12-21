import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { queries, useIsAdmin } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { PageBar } from "../../ui/kit";
import { useOrgOpenAlerts } from "../alerts/data";
import { orgQueries } from "./data";

// Organization settings (ADR 0062, mock S2; ADR 0099): every section in

type Section = {
  to:
    | "/$org/settings/general"
    | "/$org/settings/variables"
    | "/$org/settings/members"
    | "/$org/settings/groups"
    | "/$org/settings/roles"
    | "/$org/settings/agents"
    | "/$org/settings/tokens"
    | "/$org/settings/registries"
    | "/$org/settings/certificates"
    | "/$org/settings/github"
    | "/$org/settings/dns"
    | "/$org/settings/data-access"
    | "/$org/settings/analytics"
    | "/$org/settings/alerts"
    | "/$org/settings/activity"
    | "/$org/settings/archived";
  label: string;
  admin: boolean;
};

/**
 * The sections, in groups, in the column's order. The group names stay on
 * screen so the column can be scanned by kind; the palette's search reads
 * this list too, so a section found there is the one here.
 */
export const settingsGroups: { label: string; sections: Section[] }[] = [
  {
    label: "Organization",
    sections: [
      { to: "/$org/settings/general", label: "General", admin: false },
      { to: "/$org/settings/variables", label: "Variables", admin: false },
      { to: "/$org/settings/activity", label: "Activity", admin: false },
    ],
  },
  {
    label: "People",
    sections: [
      { to: "/$org/settings/members", label: "Members", admin: true },
      { to: "/$org/settings/groups", label: "Groups", admin: true },
      { to: "/$org/settings/roles", label: "Roles", admin: true },
      { to: "/$org/settings/data-access", label: "Data access", admin: true },
      { to: "/$org/settings/tokens", label: "Tokens", admin: true },
      { to: "/$org/settings/agents", label: "Agent rules", admin: true },
    ],
  },
  {
    // Where alerts go is its own question, so it has its own group.
    label: "Notifications",
    sections: [{ to: "/$org/settings/alerts", label: "Alerts", admin: false }],
  },
  {
    label: "Connections",
    sections: [
      { to: "/$org/settings/github", label: "GitHub", admin: true },
      { to: "/$org/settings/dns", label: "DNS", admin: true },
      { to: "/$org/settings/registries", label: "Registries", admin: true },
      // page says so to anyone else (ADR 0112).
      {
        to: "/$org/settings/certificates",
        label: "Certificates",
        admin: false,
      },
    ],
  },
  {
    label: "Policies",
    sections: [
      {
        to: "/$org/settings/analytics",
        label: "Analytics defaults",
        admin: false,
      },
    ],
  },
  {
    // Out of the project tree: finding an archived project to rename or
    // delete is an organization chore (ADR 0078).
    label: "Projects",
    sections: [
      {
        to: "/$org/settings/archived",
        label: "Archived projects",
        admin: true,
      },
    ],
  },
];

function useCurrentSection(): Section | undefined {
  const leaf = useLocation({ select: (l) => l.pathname.split("/").pop() });
  return settingsGroups
    .flatMap((g) => g.sections)
    .find((s) => s.to.endsWith(`/${leaf}`));
}

/**
 * A settings page's bar: its section's name as the page title, the
 * section's main action and its "···" menu on the right. Every section
 * page starts with it; the column beside it is the layout's
 * (routes/_app.$org.settings.tsx).
 */
export function OrgSettingsBar({ actions }: { actions?: ReactNode }) {
  const current = useCurrentSection();
  return <PageBar title={current?.label ?? "Settings"} actions={actions} />;
}

/**
 * The column of sections, grouped, with counts (members, tokens, archived
 * projects) and a mark on a connection that is failing; on a phone, one
 * select over the page. Admin-only
 * sections are hidden from everyone else, and their counts aren't loaded
 * for them.
 */
export function OrgSettingsColumn() {
  const org = useOrg();
  const admin = useIsAdmin();
  const current = useCurrentSection();
  const navigate = useNavigate();
  const members = useQuery({ ...orgQueries.members(), enabled: admin }).data;
  const tokens = useQuery({ ...queries.tokens(), enabled: admin }).data;
  const alerts = useOrgOpenAlerts();
  const failing = (kind: string) =>
    alerts.some(
      (a) =>
        a.kind === "connection_failed" &&
        a.target?.connection?.startsWith(`${kind}:`),
    );
  const archived = useQuery({
    ...queries.archivedProjects(),
    enabled: admin,
  }).data;
  const marks: Partial<Record<Section["to"], string | number>> = {
    "/$org/settings/members": members?.length,
    "/$org/settings/archived": archived?.length || undefined,
    "/$org/settings/tokens": tokens?.filter((t) => !t.revoked_at).length,
    "/$org/settings/dns":
      failing("cloudflare") || failing("dns") ? "!" : undefined,
    // An uploaded certificate close to its end or past it (ADR 0112).
    "/$org/settings/certificates": alerts.some(
      (a) => a.kind === "certificate_failed",
    )
      ? "!"
      : undefined,
  };
  const groups = settingsGroups
    .map((g) => ({
      label: g.label,
      sections: g.sections.filter((s) => admin || !s.admin),
    }))
    .filter((g) => g.sections.length > 0);
  return (
    <nav
      aria-label="Organization settings"
      className="border-b border-line px-4 py-2 md:sticky md:top-(--shell-top) md:max-h-[calc(100vh-var(--shell-top))] md:self-start md:w-[220px] md:shrink-0 md:overflow-y-auto md:border-r md:border-b-0 md:px-3 md:py-4"
    >
      <select
        aria-label="Settings section"
        className="field w-full md:hidden"
        value={current?.to}
        onChange={(e) => {
          const next = groups
            .flatMap((g) => g.sections)
            .find((s) => s.to === e.target.value);
          if (next) void navigate({ to: next.to, params: { org } });
        }}
      >
        {groups.map((g) => (
          <optgroup key={g.label} label={g.label}>
            {g.sections.map((s) => (
              <option key={s.to} value={s.to}>
                {s.label}
                {marks[s.to] ? ` (${marks[s.to]})` : ""}
              </option>
            ))}
          </optgroup>
        ))}
      </select>
      {groups.map((g) => {
        return (
          <div key={g.label} className="mb-3 max-md:hidden">
            <div className="px-2 pb-1 text-xs font-semibold text-sec">
              {g.label}
            </div>
            {g.sections.map((s) => {
              const mark = marks[s.to];
              return (
                <Link
                  key={s.to}
                  to={s.to}
                  params={{ org }}
                  activeProps={{ "aria-current": "page" }}
                  className="nav-row whitespace-nowrap"
                >
                  <span className="flex-1">{s.label}</span>
                  {mark === "!" ? (
                    <span className="font-mono text-xs text-warn">!</span>
                  ) : mark ? (
                    <span className="font-mono text-xs text-faint">{mark}</span>
                  ) : null}
                </Link>
              );
            })}
          </div>
        );
      })}
    </nav>
  );
}
