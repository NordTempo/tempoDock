import { useSuspenseQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { lazy, type ReactNode, Suspense, useState } from "react";
import {
  canDeploy,
  queries,
  useIsAdmin,
  useSeesPlatform,
  useSession,
} from "../../data/queries";
import type { EnvironmentView } from "../../data/types";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Menu, MoreItem, MoreMenu } from "../../ui/kit";
import { PathBar, Slash } from "../../ui/PathBar";
import { canCreateEnvironment } from "../create/access";
import { openCreate } from "../create/open";
import { MoveStrip } from "../move/MoveStrip";
import { LockForm, LockPill } from "./EnvironmentLock";
import { lockRequestDone, useLockRequested } from "./lockRequest";
import { EnvironmentSwitch, ProjectSwitch } from "./PathCrumbs";
import { useProblemTones } from "./Problems";

const MovePanel = lazy(() => import("../move/MovePanel"));

/**
 * A project's pages: its services and its activity in the picked
 * environment, two environments compared, and its settings.
 */
export type ProjectPage = "services" | "activity" | "compare" | "settings";

/**
 * The bar every project page shares: project / environment, each a switch,
 * the project's pages, the environment's lock (or, under "···", Lock) and
 * New. Compare and Settings pick their environments themselves. Under it,
 * whatever the picked environment needs said or asked: a running move and
 * its details, and the form Lock opens.
 */
export function ProjectHeader({
  project,
  environment,
  page,
}: {
  project: string;
  /** The picked environment; undefined while the project has none. */
  environment: string | undefined;
  page: ProjectPage;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const overview = useSuspenseQuery(queries.overview(project)).data;
  const session = useSession();
  const admin = useIsAdmin();
  const env = overview.environments.find(
    (e) => e.environment.name === environment,
  );
  const ref = { project, environment: environment ?? "" };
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
  const [open, setOpen] = useState<"lock" | "move" | null>(null);
  if (useLockRequested(ref) && open !== "lock") {
    lockRequestDone();
    setOpen("lock");
  }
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

  const e = env?.environment;
  const scoped = page === "services" || page === "activity";
  const tones = useProblemTones(project);
  const home = environment
    ? ({
        to: "/$org/$project/$environment",
        params: { org, project, environment },
      } as const)
    : ({ to: "/$org/$project", params: { org, project } } as const);

  return (
    <>
      <PathBar
        path={
          <>
            <span className="flex min-w-0 items-center">
              <h1 className="max-w-[26ch] truncate font-semibold">{project}</h1>
              <ProjectSwitch project={project} />
            </span>
            {scoped && environment && (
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
                      search={page === "activity" ? { tab: page } : {}}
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
              {...home}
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
              {e?.lock && <LockPill key={e.id} envRef={ref} lock={e.lock} />}
              {e && !e.lock && admin && (
                <MoreMenu label="More of this project">
                  {(close) => (
                    <MoreItem
                      close={close}
                      onClick={() => setOpen("lock")}
                      cli={`dock environment lock ${e.name} -p ${project}`}
                    >
                      Lock {e.name}
                    </MoreItem>
                  )}
                </MoreMenu>
              )}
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
      {e && scoped && (
        <EnvironmentStrips env={env} open={open} onClose={() => setOpen(null)}>
          {e.moving && open !== "move" && (
            <MoveStrip
              env={ref}
              moving={e.moving}
              movingTo={e.moving_to}
              onDetails={() => setOpen("move")}
            />
          )}
        </EnvironmentStrips>
      )}
    </>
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

function EnvironmentStrips({
  env,
  open,
  onClose,
  children,
}: {
  env: EnvironmentView;
  open: string | null;
  onClose: () => void;
  children: ReactNode;
}) {
  const { environment: e } = env;
  const ref = { project: e.project, environment: e.name };
  const operator = useSeesPlatform();
  const form =
    (open === "lock" && !e.lock && (
      <LockForm envRef={ref} onDone={onClose} />
    )) ||
    (open === "move" && (
      <Suspense fallback={null}>
        <MovePanel
          env={ref}
          server={e.server ?? ""}
          kind={e.kind}
          operator={operator}
        />
      </Suspense>
    ));
  if (!form && !children) return null;
  return (
    <div className="mx-auto flex w-full max-w-page flex-col px-4 pt-4 empty:hidden sm:px-7 [&>*:last-child]:mb-0">
      {children}
      {form}
    </div>
  );
}
