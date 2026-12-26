import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { lazy, type ReactNode, Suspense, useState } from "react";
import { ApiError } from "../../api/client";
import {
  queries,
  serviceRef,
  useCanDeploy,
  useChanges,
  useIsAdmin,
  useSeesPlatform,
} from "../../data/queries";
import type { EnvironmentView, EnvRef, ServiceLink } from "../../data/types";
import { useOrg } from "../../shell/location";
import { ago, plural } from "../../ui/format";
import { httpsHref } from "../../ui/httpsHref";
import { Icon } from "../../ui/icons";
import { Button, LockMark, Menu, MoreItem, menuItem } from "../../ui/kit";
import { openCreate } from "../create/open";
import { MoveStrip } from "../move/MoveStrip";
import { ServiceMoveStrip } from "../move/ServiceMoveStrip";
import { isMoving, leaves, movingFact } from "../move/serviceMove";
import {
  PreviewData,
  PreviewLine,
  PullRequestLink,
} from "../previews/PreviewParts";
import { nextRelease, releasedServices } from "../variables/apply";
import { ArchivedServices } from "./Archived";
import { LockForm, LockPill } from "./EnvironmentLock";
import { SleepState } from "./EnvironmentSleep";
import {
  type EnvironmentLine,
  environmentState,
  type ServiceLine,
} from "./environmentList";
import { lockRequestDone, useLockRequested } from "./lockRequest";
import { Mark } from "./Mark";
import { ServerLink } from "./Problems";
import { DatabaseRow, kindIcon, ServiceRow } from "./ServiceRow";

const MovePanel = lazy(() => import("../move/MovePanel"));

const none: ServiceLink[] = [];

/** Services a closed environment names; with more, only some in trouble. */
const named = 3;
const troubleNamed = 2;

/**
 * An environment on the project page: a line that opens to its services.
 * Closed, the line has links to the few services it holds, or to those in
 * trouble; open, the environment's own controls, and under it what it
 * waits for. `watched` is the id of the service W opens.
 */
export function EnvironmentSection({
  id,
  line,
  open,
  onToggle,
  small,
  watched,
}: {
  id: string;
  line: EnvironmentLine;
  open: boolean;
  onToggle: () => void;
  /** Whether the project is small enough for rows with a graph. */
  small: boolean;
  watched: number | undefined;
}) {
  const { view, name } = line;
  const { environment } = view;
  const ref = { project: environment.project, environment: name };
  const [locking, setLocking] = useState(false);
  if (useLockRequested(ref) && !locking) {
    lockRequestDone();
    setLocking(true);
  }
  const pr = environment.preview;
  const Heading = pr ? "h3" : "h2";
  const needs = open && !pr ? line.needs : line.allNeeds;
  const state = environmentState(view);
  return (
    <section
      id={id}
      aria-label={`${name} services`}
      className={`scroll-mt-1.5 border-t border-line ${open ? "pb-3" : ""}`}
    >
      <div
        className={`relative flex min-h-[44px] flex-wrap items-center gap-x-3 md:flex-nowrap md:gap-x-[24px] ${open ? "" : "hover:bg-panel"}`}
      >
        <div className="flex min-h-[44px] min-w-0 flex-1 items-center gap-[8px]">
          <Icon
            name={open ? "chevronDown" : "chevronRight"}
            size={12}
            className="text-mut"
          />
          {(!open || pr || needs.length > 0) && (
            <Mark of={name} state={state} needs={needs} who />
          )}
          <Heading className="flex min-w-0 items-center text-sm font-normal">
            <button
              type="button"
              aria-expanded={open}
              onClick={onToggle}
              title={pr?.title}
              className="flex min-w-0 items-center gap-[14px] text-left after:absolute after:inset-0 after:outline-info after:content-[''] focus-visible:outline-none focus-visible:after:outline-2 focus-visible:after:-outline-offset-2"
            >
              <span className="flex-none font-semibold">{name}</span>{" "}
              {pr && <span className="truncate text-sec">{pr.title}</span>}
            </button>
          </Heading>
          {!open && (
            <span className="relative">
              <LockMark lock={environment.lock} />
            </span>
          )}
        </div>
        {open ? (
          <Controls view={view} onLock={() => setLocking(true)} />
        ) : (
          <Inside line={line} />
        )}
        {(!open || pr) && (
          <span
            className={`text-right whitespace-nowrap text-mut tabular-nums md:w-[70px] ${open ? "max-md:hidden" : ""}`}
          >
            {state.label === "deploying" ? (
              <span className="text-fg">deploying</span>
            ) : (
              line.deployed && ago(new Date(line.deployed).toISOString())
            )}
          </span>
        )}
      </div>
      {locking && !environment.lock && (
        <div className="md:ml-[20px]">
          <LockForm envRef={ref} onDone={() => setLocking(false)} />
        </div>
      )}
      {open && (
        <div className="md:ml-[20px]">
          <Suspense fallback={null}>
            <Waiting view={view} />
          </Suspense>
          <Services line={line} small={small} watched={watched} />
          <ArchivedServices env={view} />
        </div>
      )}
    </section>
  );
}

/** What a closed environment says: what it waits for, and its services. */
function Inside({ line }: { line: EnvironmentLine }) {
  const org = useOrg();
  const { view, services } = line;
  const { environment, pending_changes } = view;
  const all = view.services.length;
  const links =
    all <= named
      ? services
      : services
          .filter((s) => s.needs.length > 0 || s.view.deploying)
          .slice(0, troubleNamed);
  const sleeping = (environment.sleep?.state ?? "awake") !== "awake";
  return (
    <div className="flex flex-wrap items-center gap-x-[18px] gap-y-1 max-md:order-1 max-md:basis-full max-md:pb-2.5 max-md:pl-[40px] md:flex-none md:gap-x-[20px]">
      {(environment.moving || sleeping) && (
        <span className="text-mut">{environmentState(view).label}</span>
      )}
      {view.service_move && isMoving(view.service_move) && (
        <span className="text-mut">moving services</span>
      )}
      {environment.server_updating && (
        <span className="text-mut">server updating</span>
      )}
      {pending_changes > 0 && (
        <Link
          to="/$org/$project/settings"
          params={{ org, project: environment.project }}
          search={{ env: environment.name }}
          hash="variables"
          className="relative z-10 block hover:underline"
        >
          {pending_changes} to apply
        </Link>
      )}
      {links.map((s) => (
        <ServiceName key={s.view.service.id} service={s} />
      ))}
      {all === 0 ? (
        <span className="text-mut">no services</span>
      ) : (
        all > named && (
          <span className="text-mut">{plural(all, "service")}</span>
        )
      )}
    </div>
  );
}

/** A service on a closed line, a link to it; amber when it needs someone. */
function ServiceName({
  service: { view, kind, needs },
}: {
  service: ServiceLine;
}) {
  const org = useOrg();
  const why = needs.map((n) => n.reason).join(". ");
  return (
    <Link
      to="/$org/$project/$environment/$service"
      params={{ org, ...serviceRef(view.service) }}
      title={why || undefined}
      className={`relative z-10 flex min-h-[24px] items-center gap-[8px] whitespace-nowrap underline-offset-3 hover:underline ${why ? "text-warn hover:text-warn" : ""}`}
    >
      <Icon name={kindIcon[kind]} size={15} />
      {view.service.name}
      {why && <span className="sr-only">, needs you</span>}
    </Link>
  );
}

/** Over the line's own target, and over the lines below while open. */
const over = "relative z-10 flex-none has-aria-expanded:z-40";

/** An open environment's lock and its "···". */
function Controls({
  view,
  onLock,
}: {
  view: EnvironmentView;
  onLock: () => void;
}) {
  const org = useOrg();
  const { project, name, lock, preview: pr } = view.environment;
  const ref = { project, environment: name };
  const admin = useIsAdmin();
  const canDeploy = useCanDeploy(ref);
  const row = { role: "menuitem", className: menuItem } as const;
  return (
    <>
      {lock && (
        <span
          className={`${over} max-md:order-1 max-md:basis-full max-md:pb-2.5 max-md:pl-[20px]`}
        >
          <LockPill envRef={ref} lock={lock} />
        </span>
      )}
      <span className={over}>
        <Menu
          label={`More of ${name}`}
          right
          className="inline-flex"
          button={
            <span className="flex size-[28px] items-center justify-center rounded-ctl text-mut hover:bg-hover hover:text-fg">
              <Icon name="more" size={16} />
            </span>
          }
        >
          {(close) => (
            <>
              {canDeploy && (
                <MoreItem
                  close={close}
                  onClick={() => openCreate({ kind: "service", env: ref })}
                  cli={`dock service create <name> -p ${project} -e ${name}`}
                >
                  New service
                </MoreItem>
              )}
              {pr && (
                <a
                  {...row}
                  href={httpsHref(pr.url)}
                  target="_blank"
                  rel="noreferrer"
                  onClick={close}
                >
                  Open PR #{pr.number}
                </a>
              )}
              {admin && !pr && view.services.length > 0 && (
                <MoreItem
                  close={close}
                  onClick={() => openCreate({ kind: "move", env: ref })}
                  cli={`dock service move <service>... -p ${project} -e ${name} --to <project>/${name}`}
                >
                  Move services…
                </MoreItem>
              )}
              {admin && !lock && (
                <MoreItem
                  close={close}
                  onClick={onLock}
                  cli={`dock environment lock ${name} -p ${project}`}
                >
                  Lock {name}
                </MoreItem>
              )}
              <Link
                {...row}
                to="/$org/activity"
                params={{ org }}
                search={ref}
                onClick={close}
              >
                Activity
              </Link>
              <Link
                {...row}
                to="/$org/$project/settings"
                params={{ org, project }}
                search={{ env: name }}
                onClick={close}
              >
                Settings
              </Link>
            </>
          )}
        </Menu>
      </span>
    </>
  );
}

const Note = ({ children }: { children: ReactNode }) => (
  <div className="mb-2.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-mut">
    {children}
  </div>
);

/**
 * What an open environment is waiting for or about: a move to another
 * server, its pull request and the data it copied, its sleep, a server
 * being updated, and changes to apply.
 */
function Waiting({ view }: { view: EnvironmentView }) {
  const { environment: e, pending_changes } = view;
  const ref = { project: e.project, environment: e.name };
  const operator = useSeesPlatform();
  const canDeploy = useCanDeploy(ref);
  const [details, setDetails] = useState(false);
  const pr = e.preview;
  return (
    <>
      {e.moving && !details && (
        <MoveStrip
          env={ref}
          moving={e.moving}
          movingTo={e.moving_to}
          onDetails={() => setDetails(true)}
        />
      )}
      {details && (
        <Suspense fallback={null}>
          <MovePanel
            env={ref}
            server={e.server ?? ""}
            preview={!!e.preview}
            operator={operator}
          />
        </Suspense>
      )}
      {(pr || e.sleep?.state === "asleep") && (
        <Note>
          {pr && <PullRequestLink pr={pr} />}
          {pr && <PreviewLine env={ref} />}
          <SleepState environment={e} />
          {pr && <PreviewData env={ref} canDeploy={canDeploy} />}
        </Note>
      )}
      {e.server_updating && (
        <Note>
          {e.server ? `Server ${e.server}` : "Its server"} is updating. Its
          services keep running; deploys wait until it is back.
          {e.server && <ServerLink server={e.server} />}
        </Note>
      )}
      {view.service_move && (
        <ServiceMoveStrip env={ref} move={view.service_move} />
      )}
      {pending_changes > 0 && <Staged view={view} env={ref} />}
    </>
  );
}

/** Changes that wait to be applied, and what applying them deploys. */
function Staged({ view, env }: { view: EnvironmentView; env: EnvRef }) {
  const org = useOrg();
  const changes = useChanges(env);
  const releases = releasedServices(changes, view.services).map(nextRelease);
  return (
    <Note>
      <span>
        {plural(changes.count, "change")} waiting to apply.{" "}
        {releases.length > 0
          ? `Applying creates ${releases.join(", ")}.`
          : "Nothing is redeployed."}
        {changes.last_failure && (
          <span className="text-fail">
            {" "}
            The last apply failed and was re-staged: {changes.last_failure}
          </span>
        )}
      </span>
      <Link
        to="/$org/$project/settings"
        params={{ org, project: env.project }}
        search={{ env: env.environment }}
        hash="variables"
        className="btn sm no-underline"
      >
        Review
      </Link>
    </Note>
  );
}

/** An open environment's services, or how to get the first one there. */
function Services({
  line: { view, name, services, databases },
  small,
  watched,
}: {
  line: EnvironmentLine;
  small: boolean;
  watched: number | undefined;
}) {
  const ref = { project: view.environment.project, environment: name };
  const canDeploy = useCanDeploy(ref);
  const { data: links = none, error } = useQuery({
    ...queries.serviceLinks(ref),
    enabled: view.services.length + view.databases.length > 1,
  });
  const empty = view.services.length === 0 && (
    <p className="flex flex-wrap items-center gap-x-2.5 gap-y-2 border-t border-soft pt-3 text-mut">
      No services in {name} yet.
      {canDeploy && (
        <Button
          small
          primary
          onClick={() => openCreate({ kind: "service", env: ref })}
        >
          New service
        </Button>
      )}
      <span>
        {canDeploy ? "or deploy a directory with" : "Deploy one with"}{" "}
        <code className="font-mono text-fg">dock deploy -e {name}</code>
      </span>
    </p>
  );
  const hidden = error instanceof ApiError && error.status === 403;
  if (empty && databases.length === 0) return empty;
  return (
    <>
      {empty}
      <ul>
        {services.map((s) => (
          <ServiceRow
            key={s.view.service.id}
            service={s}
            links={links}
            fact={
              view.service_move && leaves(view.service_move, ref)
                ? movingFact(view.service_move, s.view.service.name)
                : undefined
            }
            roomy={small && !view.environment.preview}
            watch={s.view.service.id === watched}
          />
        ))}
        {databases.map((d) => (
          <DatabaseRow
            key={d.name}
            database={d}
            roomy={small && !view.environment.preview}
          />
        ))}
      </ul>
      {error && !hidden && (
        <p className="mt-2 text-xs text-mut">
          Couldn't load what uses what: {error.message}
        </p>
      )}
    </>
  );
}
