import { useQueries, useQuery } from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import { useState } from "react";
import { isFailing } from "../data/problems";
import {
  queries,
  useProjects,
  useServersIfOperator,
  useSession,
} from "../data/queries";
import { remembered } from "../data/remembered";
import type { ProjectOverview, ServiceView } from "../data/types";
import { AlertTable } from "../features/alerts/AlertTable";
import { useOrgOpenAlerts } from "../features/alerts/data";
import { canCreateProject } from "../features/create/access";
import { openCreate } from "../features/create/open";
import {
  type Failure,
  type HomeSort,
  homeProject,
  homeSorts,
  matches,
  sortProjects,
} from "../features/overview/home";
import { defaultEnvironment } from "../features/overview/load";
import { ProjectCards, ProjectLines } from "../features/overview/Projects";
import { useOrg } from "../shell/location";
import { cliInstallLine } from "../ui/cliInstall";
import { plural } from "../ui/format";
import { useChanged } from "../ui/hooks";
import { Icon } from "../ui/icons";
import { Button, CopyButton, Page, PageBar } from "../ui/kit";
import { containerState, isCrashLooping, isUnhealthy } from "../ui/status";

// An organization's home ("/" lands here too), Projects in the menu: every
// project as a card with a small map of its services, or as a line, those
// that need someone first; alerts about no project (servers, updates)
// above them. With no projects yet, it offers to create one or says how to
// deploy from a terminal.
export const Route = createFileRoute("/_app/$org/")({
  loader: async ({ context: { queryClient } }) => {
    const projects = await queryClient.ensureQueryData(queries.projects());
    await Promise.allSettled(
      projects.map(async ({ name: project }) => {
        const shown = shownEnvironment(
          await queryClient.ensureQueryData(queries.overview(project)),
        );
        if (!shown || shown.services.length < 2) return;
        await queryClient.ensureQueryData(
          queries.serviceLinks({
            project,
            environment: shown.environment.name,
          }),
        );
      }),
    );
  },
  component: Home,
});

/** The environment a project shows here: the one its page opens on. */
const shownEnvironment = (o: ProjectOverview) => {
  const name = defaultEnvironment(o);
  return o.environments.find((e) => e.environment.name === name);
};

function failure(s: ServiceView): Failure | undefined {
  if (!isFailing(s)) return undefined;
  const { status } = s.service;
  return {
    how: containerState(s.service).label,
    alert:
      isUnhealthy(status) && !isCrashLooping(status)
        ? "unhealthy"
        : "crash_loop",
  };
}

/** More projects than this get a filter and a sort. */
const toolsPast = 12;

const views = ["cards", "lines"] as const;
type View = (typeof views)[number];
const lastView = remembered("projects.view", views, "cards");

const sorts = Object.keys(homeSorts) as HomeSort[];

function Home() {
  const projects = useProjects();
  const canCreate = canCreateProject(useSession());
  const overviews = useQueries({
    queries: projects.map((p) => queries.overview(p.name)),
  });
  const alerts = useOrgOpenAlerts();
  const [view, setView] = useState(lastView.get);
  const [text, setText] = useState("");
  const [picked, setPicked] = useState<HomeSort>("needs");
  const [onlyNeeds, setOnlyNeeds] = useState(false);
  const tools = projects.length > toolsPast;
  const sort = tools ? picked : "needs";
  const filter = tools ? text.trim() : "";
  const { data: traffic } = useQuery({
    ...queries.projectsTraffic(),
    enabled: sort === "traffic",
  });

  const all = overviews.flatMap(({ data }) =>
    data
      ? [
          homeProject({
            overview: data,
            environment: shownEnvironment(data),
            alerts: alerts.filter((a) => a.project === data.project.name),
            failure,
          }),
        ]
      : [],
  );
  const need = all.filter((p) => p.needs.length > 0).length;
  if (useChanged(need) && need === 0) setOnlyNeeds(false);
  if (projects.length === 0) return <NoProjects />;

  const shown = sortProjects(
    all.filter((p) => (!onlyNeeds || p.needs.length > 0) && matches(p, filter)),
    sort,
    new Map(
      traffic?.projects?.map((t) => [
        t.project,
        (t.requests ?? []).reduce((a, b) => a + b, 0),
      ]),
    ),
  );
  const names = new Set(projects.map((p) => p.name));
  const elsewhere = alerts.filter((a) => !a.project || !names.has(a.project));
  const missing = projects.filter((_, i) => !overviews[i]?.data);
  const Projects = view === "cards" ? ProjectCards : ProjectLines;
  return (
    <>
      <PageBar
        title="Projects"
        after={
          <span className={`text-mut ${tools ? "max-sm:basis-full" : ""}`}>
            {filter || onlyNeeds ? `${shown.length} of ` : ""}
            {plural(projects.length, "project")}
            {need > 0 && (
              <>
                {" · "}
                <button
                  type="button"
                  aria-pressed={onlyNeeds}
                  onClick={() => setOnlyNeeds(!onlyNeeds)}
                  className="text-warn underline-offset-3 hover:underline aria-pressed:underline"
                >
                  {need} {need === 1 ? "needs" : "need"} you
                </button>
              </>
            )}
          </span>
        }
        actions={
          <>
            {tools && (
              <>
                <input
                  type="search"
                  aria-label="Filter projects"
                  placeholder="Filter by project, service or address"
                  value={text}
                  onChange={(e) => setText(e.target.value)}
                  className="h-[31px] w-[260px] rounded-ctl border border-field px-2.5 text-ctl max-sm:w-full"
                />
                <select
                  aria-label="Sort projects"
                  value={sort}
                  onChange={(e) => {
                    const by = sorts.find((s) => s === e.target.value);
                    if (by) setPicked(by);
                  }}
                  className="h-[31px] max-sm:flex-1"
                >
                  {sorts.map((s) => (
                    <option key={s} value={s}>
                      {homeSorts[s]}
                    </option>
                  ))}
                </select>
              </>
            )}
            <ViewSwitch
              value={view}
              onChange={(v) => {
                lastView.set(v);
                setView(v);
              }}
            />
            {canCreate && (
              <Button
                primary
                className={
                  tools ? "max-sm:absolute max-sm:top-2 max-sm:right-4" : ""
                }
                onClick={() => openCreate({ kind: "project" })}
              >
                New project
              </Button>
            )}
          </>
        }
      />
      <Page>
        {elsewhere.length > 0 && (
          <AlertTable scope="org" alerts={elsewhere} resolvable brief />
        )}
        {shown.length > 0 ? (
          <Projects projects={shown} />
        ) : (
          filter && <p className="text-mut">No project matches "{filter}".</p>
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

function ViewSwitch({
  value,
  onChange,
}: {
  value: View;
  onChange: (v: View) => void;
}) {
  return (
    <fieldset className="seg" aria-label="View">
      {views.map((v) => (
        <button
          key={v}
          type="button"
          aria-pressed={v === value}
          onClick={() => onChange(v)}
          className="gap-[7px]"
        >
          <Icon name={v === "cards" ? "grid" : "list"} />
          {v === "cards" ? "Cards" : "Lines"}
        </button>
      ))}
    </fieldset>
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
      <Page measure="max-w-[720px]">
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
