import { createFileRoute, Link } from "@tanstack/react-router";
import { useState } from "react";
import { useIsAdmin } from "../data/queries";
import { openCreate } from "../features/create/open";
import { databasesQuery, useDatabases } from "../features/databases/data";
import {
  backupFailed,
  environmentsOf,
  matches,
  type OrgDatabase,
  typeOf,
} from "../features/databases/list";
import { MemoryUsage } from "../features/service/Usage";
import { useShortcuts } from "../shell/keys";
import { useOrg } from "../shell/location";
import { ago } from "../ui/format";
import { Icon } from "../ui/icons";
import { Act, Glyph, Page, PageBar, Panel } from "../ui/kit";
import { servingState, toneText } from "../ui/status";

type Search = { environment?: string };

export const Route = createFileRoute("/_app/$org/databases/")({
  validateSearch: (s: Record<string, unknown>): Search => ({
    environment:
      typeof s.environment === "string" && s.environment
        ? s.environment
        : undefined,
  }),
  loader: ({ context: { queryClient } }) =>
    queryClient.ensureQueryData(databasesQuery),
  component: DatabasesPage,
});

const FILTER_FROM = 9;

function DatabasesPage() {
  const all = useDatabases();
  const [text, setText] = useState("");
  const environments = environmentsOf(all);
  const picked = Route.useSearch().environment;
  const environment =
    picked && environments.includes(picked) ? picked : environments[0];
  const here = all.filter((d) => d.environment === environment);
  const filters = here.length >= FILTER_FROM;
  const rows = filters ? here.filter((d) => matches(d, text)) : here;
  const [shared, own] = [
    rows.filter((d) => d.shared),
    rows.filter((d) => !d.shared),
  ];
  const add = () => openCreate({ kind: "database", environment });
  const admin = useIsAdmin();
  useShortcuts(admin ? [{ key: "n", label: "add database", run: add }] : []);
  return (
    <>
      <PageBar
        title="Databases"
        actions={
          admin && (
            <Act primary cli="dock db create <name>" onClick={add}>
              Add database <kbd>N</kbd>
            </Act>
          )
        }
      />
      <Page gap="gap-3">
        {(environments.length > 1 || filters) && (
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
            {environments.length > 1 && environment && (
              <EnvironmentSwitch
                environments={environments}
                environment={environment}
                failing={(name) =>
                  all.some((d) => d.environment === name && backupFailed(d))
                }
              />
            )}
            {filters && (
              <input
                type="search"
                aria-label="Filter databases"
                placeholder="Filter by project, name or type"
                value={text}
                onChange={(e) => setText(e.target.value)}
                className="h-[31px] w-[260px] rounded-ctl border border-field px-2.5 text-ctl max-sm:w-full"
              />
            )}
          </div>
        )}
        {rows.length === 0 ? (
          <p className="border-t border-line pt-3 text-mut">
            {all.length === 0 ? "No databases yet." : "No database matches."}
          </p>
        ) : (
          <div className="flex flex-col gap-7">
            <Databases title="Shared" users="Projects" rows={shared} />
            <Databases title="In one project" users="Services" rows={own} />
          </div>
        )}
      </Page>
    </>
  );
}

/** The columns after the name, where there is room, the same in both tables. */
const columns = {
  type: "w-[16%] @max-[560px]:hidden",
  users: "w-[24%] max-w-0 truncate @max-[800px]:hidden",
  memory: "w-[14%] text-right @max-[800px]:hidden",
  backup: "text-right @min-[800px]:w-[12%]",
  server: "w-[12%] @max-[960px]:hidden",
};

function Databases({
  title,
  users,
  rows,
}: {
  title: string;
  /** What uses them. */
  users: string;
  rows: readonly OrgDatabase[];
}) {
  if (rows.length === 0) return null;
  const servers = rows.some((d) => d.server);
  return (
    <Panel className="@container">
      <table className="tabular-nums">
        <thead>
          <tr>
            <th>{title}</th>
            <th className={columns.type}>Type</th>
            <th className={columns.users}>{users}</th>
            <th className={columns.memory}>Memory</th>
            <th className={columns.backup}>Backup</th>
            {servers && <th className={columns.server}>Server</th>}
            <th>
              <span className="sr-only">Open</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((d) => (
            <Row
              key={`${d.project}/${d.service}`}
              database={d}
              servers={servers}
            />
          ))}
        </tbody>
      </table>
    </Panel>
  );
}

const SEGMENTS = 3;

function EnvironmentSwitch({
  environments,
  environment,
  failing,
}: {
  environments: readonly string[];
  environment: string;
  failing: (name: string) => boolean;
}) {
  const navigate = Route.useNavigate();
  const pick = (name: string) =>
    navigate({ search: { environment: name }, replace: true });
  if (environments.length > SEGMENTS)
    return (
      <select
        aria-label="Environment"
        value={environment}
        onChange={(e) => pick(e.target.value)}
        className="h-[31px]"
      >
        {environments.map((name) => (
          <option key={name} value={name}>
            {failing(name) ? `${name} ▲` : name}
          </option>
        ))}
      </select>
    );
  return (
    <span className="seg">
      {environments.map((name) => (
        <button
          key={name}
          type="button"
          aria-pressed={name === environment}
          onClick={() => pick(name)}
        >
          {name}
          {failing(name) && (
            <span className="ml-1.5 text-warn" title="A backup failed">
              <Glyph char="▲" />
            </span>
          )}
        </button>
      ))}
    </span>
  );
}

function Row({
  database: d,
  servers,
}: {
  database: OrgDatabase;
  servers: boolean;
}) {
  const org = useOrg();
  const { project, environment, service } = d;
  const state = servingState(d);
  const users = (d.shared ? d.projects : d.used_by) ?? [];
  return (
    <tr className="row-link">
      <td className="max-w-0 whitespace-normal">
        <span className="flex min-w-0 items-center gap-2">
          <span className={toneText[state.tone]} title={state.label}>
            <Glyph char={state.glyph ?? "○"} />
            <span className="sr-only">{state.label}</span>
          </span>
          <Link
            to="/$org/$project/$environment/$service"
            params={{ org, project, environment, service }}
            className="row-main min-w-0 truncate hover:underline"
          >
            {!d.shared && `${project} / `}
            <span className="font-semibold">{service}</span>
          </Link>
        </span>
        <span className="mt-0.5 flex flex-wrap gap-x-3 pl-[15px] text-xs text-mut @min-[960px]:hidden">
          <span className="@min-[560px]:hidden">{typeOf(d)}</span>
          <span className="@min-[800px]:hidden">
            <MemoryUsage service={d} />
          </span>
          {d.server && <span className="font-mono">{d.server}</span>}
          {users.length > 0 && (
            <span className="wrap-anywhere @min-[800px]:hidden">
              used by {users.join(", ")}
            </span>
          )}
        </span>
      </td>
      <td className={columns.type}>{typeOf(d)}</td>
      <td className={`text-mut ${columns.users}`}>
        {users.length > 0 ? users.join(", ") : d.shared && "nothing yet"}
      </td>
      <td className={columns.memory}>
        <MemoryUsage service={d} />
      </td>
      <td className={columns.backup}>
        <Backup database={d} />
      </td>
      {servers && (
        <td className={`font-mono text-mut ${columns.server}`}>{d.server}</td>
      )}
      <td className="row-go" aria-hidden>
        <Icon name="chevronRight" size={14} />
      </td>
    </tr>
  );
}

function Backup({ database: d }: { database: OrgDatabase }) {
  const org = useOrg();
  const { project, environment, service, backup } = d;
  if (!backup) return <span className="text-mut">none</span>;
  const at = ago(backup.finished_at ?? backup.started_at);
  if (!backupFailed(d))
    return (
      <span className="text-mut">
        {backup.status === "running" ? "running" : at}
      </span>
    );
  return (
    <Link
      to="/$org/$project/$environment/$service/settings"
      hash="backups"
      params={{ org, project, environment, service }}
      title={backup.error}
      className="text-warn hover:underline"
    >
      <Glyph char="▲" /> {backup.status === "failed" ? "failed" : "incomplete"}{" "}
      {at}
    </Link>
  );
}
