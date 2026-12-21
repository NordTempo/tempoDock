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
import { envSegment } from "../../shell/context";
import { EnvButtons } from "../../shell/EnvButtons";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Icon } from "../../ui/icons";
import { Act, PageBar } from "../../ui/kit";
import { TabStrip } from "../../ui/TabStrip";
import { canCreateEnvironment } from "../create/access";
import { openCreate } from "../create/open";
import { MoveStrip } from "../move/MoveStrip";
import { LockForm, LockPill } from "./EnvironmentLock";
import { lockRequestDone, useLockRequested } from "./lockRequest";
import { useProblemTones } from "./Problems";

const MovePanel = lazy(() => import("../move/MovePanel"));

/**
 * A project page's tabs: Services and Activity for the picked
 * environment, then Settings. "settings" is the Settings tab on one
 * environment's settings, "project" on the project's own, which no
 * environment scopes.
 */
export type ProjectTab =
  | "services"
  | "activity"
  | "compare"
  | "settings"
  | "project";

/**
 * The header every project page shares (Services, Activity, Settings),
 * one row per scope. The project's row: its name and the environment
 * switch. The environment's row: its tabs, then its lock (a pill that
 * opens the lock's details and controls) or Lock, and New service. Its
 * other actions are rows of its settings. Under it, whatever the picked
 * environment needs said or asked: a running move and its details, and
 * the form Lock opens. On the project's own settings, which no
 * environment scopes, no environment is marked and its actions, lock and
 * strips stay away.
 */
export function ProjectHeader({
  project,
  environment,
  tab,
}: {
  project: string;
  /** The picked environment; undefined while the project has none. */
  environment: string | undefined;
  tab: ProjectTab;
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
  const toggle = (what: NonNullable<typeof open>) =>
    setOpen(open === what ? null : what);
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
  const envCli = (args: string) => `dock environment ${args} -p ${project}`;
  const projectWide = tab === "project" || tab === "compare";

  return (
    <>
      <div className="z-10 bg-page md:sticky md:top-(--shell-top)">
        <PageBar
          title={project}
          after={
            <EnvironmentSwitch
              project={project}
              environment={environment}
              tab={tab}
              canNew={canNewEnv}
            />
          }
          actions={
            !projectWide && (
              <>
                {e &&
                  (e.lock ? (
                    <LockPill key={e.id} envRef={ref} lock={e.lock} />
                  ) : (
                    admin && (
                      <Act
                        small
                        cli={envCli(`lock ${e.name}`)}
                        aria-expanded={open === "lock"}
                        onClick={() => toggle("lock")}
                      >
                        <Icon name="lock" size={12} /> Lock {e.name}
                      </Act>
                    )
                  ))}
                {newService && (
                  <Act
                    primary
                    cli={`dock service create <name> -p ${project} -e ${target?.environment.name}`}
                    onClick={newService}
                  >
                    New service <kbd>N</kbd>
                  </Act>
                )}
              </>
            )
          }
        />
        <ProjectTabs project={project} environment={environment} tab={tab} />
      </div>
      {e && !projectWide && (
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

function EnvironmentSwitch({
  project,
  environment,
  tab,
  canNew,
}: {
  project: string;
  environment: string | undefined;
  tab: ProjectTab;
  canNew: boolean;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const { environments } = useSuspenseQuery(queries.overview(project)).data;
  const tones = useProblemTones(project);
  const off = tab === "project" || tab === "compare";
  const go = (name: string) =>
    tab === "settings" || tab === "project"
      ? navigate({
          to: "/$org/$project/settings",
          params: { org, project },
          search: { env: name },
        })
      : navigate({
          to: "/$org/$project/$environment",
          params: { org, project, environment: name },
          search: tab === "activity" ? { tab } : {},
        });
  return (
    <EnvButtons
      nav
      environments={environments.map((e) => e.environment)}
      picked={off ? undefined : environment}
      onPick={go}
      tones={tones}
    >
      {canNew && (
        <button
          type="button"
          aria-label="New environment"
          title={`New environment (dock environment create <name> -p ${project})`}
          onClick={() => openCreate({ kind: "environment", project })}
          className={`${envSegment} ${environments.length > 0 ? "border-l border-edge" : ""}`}
        >
          +
        </button>
      )}
    </EnvButtons>
  );
}

function ProjectTabs({
  project,
  environment,
  tab,
}: {
  project: string;
  environment: string | undefined;
  tab: ProjectTab;
}) {
  const org = useOrg();
  const overview = useSuspenseQuery(queries.overview(project)).data;
  const staged = overview.environments.some((e) => e.pending_changes > 0);
  const here = { "aria-current": "page" as const };
  const exact = { exact: true, includeSearch: true };
  return (
    <TabStrip label="Project">
      {environment ? (
        <>
          <Link
            to="/$org/$project/$environment"
            params={{ org, project, environment }}
            activeOptions={exact}
            {...(tab === "services" && here)}
          >
            Services
          </Link>
          <Link
            to="/$org/$project/$environment"
            params={{ org, project, environment }}
            search={{ tab: "activity" }}
            activeOptions={exact}
            {...(tab === "activity" && here)}
          >
            Activity
          </Link>
        </>
      ) : (
        <Link
          to="/$org/$project"
          params={{ org, project }}
          activeOptions={exact}
          {...(tab === "services" && here)}
        >
          Services
        </Link>
      )}
      {overview.environments.length > 1 && (
        <Link
          to="/$org/$project/compare"
          params={{ org, project }}
          title="Compare environments (C)"
          activeOptions={{ includeSearch: false }}
        >
          Compare
        </Link>
      )}
      <Link
        to="/$org/$project/settings"
        params={{ org, project }}
        search={environment && tab !== "project" ? { env: environment } : {}}
        title="Settings (S)"
        activeOptions={exact}
        {...((tab === "settings" || tab === "project") && here)}
      >
        Settings
        {staged && (
          <span
            className="ml-1.5 text-warn"
            role="img"
            aria-label=", changes waiting to apply"
            title="Changes waiting to apply"
          >
            <span className="dot" />
          </span>
        )}
      </Link>
    </TabStrip>
  );
}
