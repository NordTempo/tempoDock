import { useQueries, useQuery } from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import { useState } from "react";
import {
  queries,
  useProjects,
  useServersIfOperator,
  useSession,
} from "../data/queries";
import { AlertTable } from "../features/alerts/AlertTable";
import { useOrgOpenAlerts } from "../features/alerts/data";
import { groupAlerts } from "../features/alerts/summary";
import { canCreateProject } from "../features/create/access";
import { openCreate } from "../features/create/open";
import { Board } from "../features/overview/Board";
import { boardProject, byUrgency } from "../features/overview/boardData";
import { useOrg } from "../shell/location";
import { cliInstallLine } from "../ui/cliInstall";
import { plural } from "../ui/format";
import { Button, CopyButton, Page, PageBar } from "../ui/kit";

// An organization's home ("/" lands here too), Projects in the top bar:
// every project as a cell on a board, worst first, each with what needs
// someone there and the button to it; alerts about no project (servers,
// updates) above it. Errors and status pages have their own views in the
// top bar. With no projects yet, it offers to create one or says how to
// deploy from a terminal.
export const Route = createFileRoute("/_app/$org/")({
  loader: async ({ context: { queryClient } }) => {
    const projects = await queryClient.ensureQueryData(queries.projects());
    await Promise.allSettled(
      projects.map((p) =>
        queryClient.ensureQueryData(queries.overview(p.name)),
      ),
    );
  },
  component: Home,
});

const FILTER_FROM = 12;

function Home() {
  const org = useOrg();
  const projects = useProjects();
  const canCreate = canCreateProject(useSession());
  const overviews = useQueries({
    queries: projects.map((p) => queries.overview(p.name)),
  });
  const alerts = useOrgOpenAlerts();
  const traffic = useQuery(queries.projectsTraffic()).data;
  const [filter, setFilter] = useState("");
  if (projects.length === 0) return <NoProjects />;
  const names = new Set(projects.map((p) => p.name));
  const elsewhere = alerts.filter((a) => !a.project || !names.has(a.project));
  const missing = projects.filter((_, i) => !overviews[i]?.data);
  const ranked = overviews
    .flatMap((q) => (q.data ? [q.data] : []))
    .map((o) =>
      boardProject(
        o,
        alerts.filter((a) => a.project === o.project.name),
      ),
    )
    .sort(byUrgency);
  const need = ranked.filter((p) => p.alerts.length > 0 || p.rank === 4).length;
  const q = projects.length >= FILTER_FROM ? filter.trim().toLowerCase() : "";
  const shown = q
    ? ranked.filter((p) => p.overview.project.name.toLowerCase().includes(q))
    : ranked;
  const lines = traffic && {
    since: Date.parse(traffic.since),
    projects: new Map(
      (traffic.projects ?? []).map((t) => [t.project, t.requests ?? []]),
    ),
  };
  return (
    <>
      <PageBar
        title="Projects"
        after={
          <span className="text-mut">
            {plural(projects.length, "project")} ·{" "}
            {need > 0 ? (
              <Link to="/$org/inbox" params={{ org }} className="text-warn">
                {need} need you
              </Link>
            ) : (
              <span className="text-ok">nothing needs you</span>
            )}
          </span>
        }
        actions={
          <>
            {projects.length >= FILTER_FROM && (
              <input
                type="search"
                aria-label="Filter projects"
                placeholder="Filter projects"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                className="min-h-[28px] w-[220px] rounded-ctl border border-field px-2.5 placeholder:text-faint"
              />
            )}
            {canCreate && (
              <Button primary onClick={() => openCreate({ kind: "project" })}>
                New project
              </Button>
            )}
          </>
        }
      />
      <Page width="max-w-none">
        {elsewhere.length > 0 && (
          <AlertTable
            scope="org"
            groups={groupAlerts(elsewhere)}
            resolvable
            brief
          />
        )}
        {shown.length > 0 ? (
          <Board projects={shown} fold={!q} traffic={lines} />
        ) : (
          <p className="text-mut">No project matches “{filter}”.</p>
        )}
        {missing.length > 0 && (
          <p className="text-mut">
            Couldn't load {missing.map((p) => p.name).join(", ")}. Their own
            pages say why.
          </p>
        )}
      </Page>
    </>
  );
}

function NoProjects() {
  const org = useOrg();
  const server = useServersIfOperator().find((s) => s.local)?.name;
  const canCreate = canCreateProject(useSession());
  const steps = [
    [
      cliInstallLine(window.location.origin),
      "Installs the dock CLI (macOS, Linux or WSL) and signs you in. Have it already: dock login.",
    ],
    [
      "dock project create my-app",
      "Creates the project with a production environment.",
    ],
    [
      "dock link -p my-app",
      "Run it in your app's folder, so later commands need no flags.",
    ],
    [
      "dock deploy -s web",
      "Builds the folder, starts and health checks it. The service is created on first deploy.",
    ],
  ];
  return (
    <>
      <PageBar
        title="Projects"
        actions={
          canCreate && (
            <Button primary onClick={() => openCreate({ kind: "project" })}>
              New project
            </Button>
          )
        }
      />
      <Page width="max-w-[720px]">
        {canCreate && (
          <p className="text-mut">
            Create a project, then add services from an image, a GitHub
            repository or a template.
          </p>
        )}
        <p className="text-mut">
          {canCreate ? "Or deploy" : "Deploy"} your first app from its folder.
          {server && (
            <>
              {" "}
              It runs on <span className="font-mono text-fg">{server}</span>,
              the server you connected.
            </>
          )}
        </p>
        <ol className="border-t border-line">
          {steps.map(([command = "", note], i) => (
            <li
              key={command}
              className="grid grid-cols-[28px_minmax(0,1fr)_auto] items-baseline gap-x-3.5 gap-y-1 border-b border-soft py-3.5"
            >
              <span className="font-mono text-mut">{i + 1}</span>
              <code className="font-mono">{command}</code>
              <CopyButton text={command} />
              <span />
              <span className="col-span-2 text-mut">{note}</span>
            </li>
          ))}
        </ol>
        <p className="text-mut">
          This page lists the project once it appears. Letting an agent do it?{" "}
          <Link to="/$org/settings/tokens" params={{ org }}>
            Create a deploy token
          </Link>
          .
        </p>
      </Page>
    </>
  );
}
