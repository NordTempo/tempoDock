import { useSuspenseQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { canDeploy, queries, useSession } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Menu, MoreItem } from "../../ui/kit";
import { PathBar, Slash } from "../../ui/PathBar";
import { canCreateEnvironment } from "../create/access";
import { openCreate } from "../create/open";
import { EnvironmentSwitch, ProjectSwitch } from "./PathCrumbs";
import { useProblemTones } from "./Problems";

/**
 * A project's pages: its services by environment, its activity in the
 * picked one, two environments compared, and its settings.
 */
export type ProjectPage = "services" | "activity" | "compare" | "settings";

/**
 * The bar every project page shares: the project (a switch), its pages
 * and New. Activity also has a switch for its environment; Compare and
 * Settings pick theirs themselves, and Services shows them all.
 */
export function ProjectHeader({
  project,
  environment,
  page,
}: {
  project: string;
  /** The environment the pages open on; undefined while there is none. */
  environment: string | undefined;
  page: ProjectPage;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const overview = useSuspenseQuery(queries.overview(project)).data;
  const session = useSession();
  const canNewEnv = canCreateEnvironment(session, project);
  const deployable = overview.environments.filter((e) =>
    canDeploy(session, { project, environment: e.environment.name }),
  );
  const target =
    deployable.find((e) => e.environment.name === environment) ?? deployable[0];
  const newService = target
    ? () =>
        openCreate({
          kind: "service",
          env: { project, environment: target.environment.name },
        })
    : undefined;
  const settings = () =>
    navigate({
      to: "/$org/$project/settings",
      params: { org, project },
      search: environment ? { env: environment } : {},
    });
  const compare = () =>
    navigate({ to: "/$org/$project/compare", params: { org, project } });
  useShortcuts([
    ...(overview.environments.length > 1
      ? [{ key: "c", label: "compare", run: compare }]
      : []),
    { key: "s", label: "settings", run: settings },
    ...(newService
      ? [{ key: "n", label: "new service", run: newService }]
      : []),
  ]);

  const scoped = page === "services" || page === "activity";
  const tones = useProblemTones(project);

  return (
    <PathBar
      path={
        <>
          <span className="flex min-w-0 items-center">
            <h1 className="max-w-[26ch] truncate font-semibold">{project}</h1>
            <ProjectSwitch project={project} />
          </span>
          {page === "activity" && environment && (
            <>
              <Slash />
              <EnvironmentSwitch
                environments={overview.environments.map((v) => v.environment)}
                picked={environment}
                tones={tones}
                row={({ name }, { key, ...props }) => (
                  <Link
                    key={key}
                    to="/$org/$project/$environment"
                    params={{ org, project, environment: name }}
                    search={{ tab: page }}
                    {...props}
                  />
                )}
              />
            </>
          )}
        </>
      }
      label="Project"
      tabs={
        <>
          <Link
            to="/$org/$project"
            params={{ org, project }}
            activeOptions={{ exact: true }}
            aria-current={page === "services" ? "page" : undefined}
          >
            Services
          </Link>
          {environment && (
            <Link
              to="/$org/$project/$environment"
              params={{ org, project, environment }}
              search={{ tab: "activity" }}
              aria-current={page === "activity" ? "page" : undefined}
            >
              Activity
            </Link>
          )}
          {overview.environments.length > 1 && (
            <Link
              to="/$org/$project/compare"
              params={{ org, project }}
              title="Compare environments (C)"
            >
              Compare
            </Link>
          )}
          <Link
            to="/$org/$project/settings"
            params={{ org, project }}
            search={environment ? { env: environment } : {}}
            activeOptions={{ includeSearch: false }}
            title="Settings (S)"
          >
            Settings
          </Link>
        </>
      }
      actions={
        scoped && (
          <div className="ml-auto flex flex-wrap items-center gap-2 py-2">
            <NewMenu
              project={project}
              target={target?.environment.name}
              newService={newService}
              canNewEnv={canNewEnv}
            />
          </div>
        )
      }
    />
  );
}

function NewMenu({
  project,
  target,
  newService,
  canNewEnv,
}: {
  project: string;
  /** The environment a new service goes in. */
  target: string | undefined;
  newService: (() => void) | undefined;
  canNewEnv: boolean;
}) {
  if (!newService && !canNewEnv) return null;
  return (
    <Menu
      label="New"
      right
      className="inline-flex"
      button={<span className="btn pri">New</span>}
    >
      {(close) => (
        <>
          {newService && (
            <MoreItem
              close={close}
              onClick={newService}
              keyHint="N"
              cli={`dock service create <name> -p ${project} -e ${target}`}
            >
              Service
            </MoreItem>
          )}
          {canNewEnv && (
            <MoreItem
              close={close}
              onClick={() => openCreate({ kind: "environment", project })}
              cli={`dock environment create <name> -p ${project}`}
            >
              Environment
            </MoreItem>
          )}
        </>
      )}
    </Menu>
  );
}
