import { useSuspenseQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { canDeploy, queries, useSession } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Menu, MoreItem } from "../../ui/kit";
import { PathBar } from "../../ui/PathBar";
import { canCreateEnvironment } from "../create/access";
import { openCreate } from "../create/open";
import { useNewDatabase } from "../databases/connections";
import { ProjectSwitch } from "./PathCrumbs";

/**
 * A project's pages: its services by environment, its activity in all of
 * them, two environments compared, and its settings.
 */
export type ProjectPage = "services" | "activity" | "compare" | "settings";

/**
 * The bar every project page shares: the project (a switch), its pages
 * and New. Services and Activity show every environment; Compare and
 * Settings pick theirs themselves.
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
  const env = target && { project, environment: target.environment.name };
  const newService = env && (() => openCreate({ kind: "service", env }));
  const databaseIn = useNewDatabase();
  const newDatabase = env && (() => openCreate(databaseIn(env)));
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

  return (
    <PathBar
      path={
        <span className="flex min-w-0 items-center">
          <h1 className="max-w-[26ch] truncate font-semibold">{project}</h1>
          <ProjectSwitch project={project} />
        </span>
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
          <Link
            to="/$org/$project"
            params={{ org, project }}
            search={{ tab: "activity" }}
            activeOptions={{ exact: true }}
          >
            Activity
          </Link>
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
              newDatabase={newDatabase}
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
  newDatabase,
  canNewEnv,
}: {
  project: string;
  /** The environment a new service goes in. */
  target: string | undefined;
  newService: (() => void) | undefined;
  /** One of its own or a shared one. */
  newDatabase: (() => void) | undefined;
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
          {newDatabase && (
            <MoreItem
              close={close}
              onClick={newDatabase}
              cli={`dock service create db --template postgres -p ${project} -e ${target}`}
            >
              Database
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
