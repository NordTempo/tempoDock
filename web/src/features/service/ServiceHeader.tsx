import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { lazy, type ReactNode, Suspense, useState } from "react";
import { useRollback } from "../../data/mutations";
import {
  envPath,
  findService,
  listenPort,
  queries,
  serviceRef as refOf,
  useCanDeploy,
  useChanges,
  useDeployBlock,
  useEnvironment,
  useIsAdmin,
  useIsSharedDatabase,
  useReleases,
  useService,
  useWhyNot,
} from "../../data/queries";
import type { ServiceRef, ServiceView } from "../../data/types";
import { watchQuery } from "../../data/watch";
import { type Shortcut, useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { copyText } from "../../ui/copyText";
import { Dialog } from "../../ui/Dialog";
import { ago, plural, since } from "../../ui/format";
import {
  Act,
  Confirm,
  ErrorText,
  Glyph,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  StateText,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import {
  envServerState,
  failurePhrase,
  healthRestarts,
  isCrashLooping,
  isUnhealthy,
  oomPhrase,
  stepPhrase,
} from "../../ui/status";
import { ConnectHint } from "../connect/ConnectHint";
import { openCreate } from "../create/open";
import { openDeploy } from "../deploy/start";
import { treeURL, useGitSource } from "../git/api";
import { sleepCli, useWakeEnvironment } from "../overview/EnvironmentSleep";
import { DeployBlocked } from "../servers/parts";
import { ApplyControl } from "../variables/ApplyBox";
import { ArchiveConfirm } from "./ArchiveConfirm";
import { CancelDeploy } from "./CancelDeploy";
import { useRestartService, useStartService, useStopService } from "./data";
import { Chevron, FactLabel, factRow } from "./facts";
import { RollbackConfirm } from "./ReleasesTable";
import {
  errorSummary,
  imageLabel,
  imageSetting,
  rollbackTarget,
  shortImage,
} from "./releases";
import { UptimeFact, VisitorsFact } from "./Signals";
import { serviceTabs } from "./tabs";
import { CpuUsage, MemoryUsage } from "./Usage";
import { useServicePlace } from "./useServicePlace";

const RenameService = lazy(() => import("./RenameService"));

/**
 * The Overview's facts, a row each: one thing about the service that its
 * graphs and connections don't say, opening its one home (ADR 0099): the
 * image, backups and server open their Settings sections, resources and
 * uptime Resources, visitors the site in Analytics. No buttons of their
 * own; the row is the target, with a chevron. Two columns when nothing is
 * beside them.
 */
export function ServiceFacts({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const view = useService(ref);
  const { environment } = useEnvironment(ref);
  const { service } = view;
  const repo = useGitSource(ref).data?.connection;
  const image = imageSetting(service, useReleases(ref));
  const running = view.active_release
    ? imageLabel(view.active_release)
    : service.image;
  const settings = "/$org/$project/$environment/$service/settings" as const;
  const params = { org, ...ref };
  const server = environment.server;
  const serverDown =
    environment.server_status !== "online" || environment.server_updating
      ? envServerState(environment)
      : undefined;
  return (
    <div className="grid content-start gap-x-12 @3xl:only:grid-cols-2 @4xl:only:col-span-full @4xl:not-only:*:pl-7">
      <Link to={settings} params={params} hash="source" className={factRow}>
        <FactLabel>{running ? "Image" : "Source"}</FactLabel>
        <span className="flex min-w-0 flex-col">
          <span className="truncate font-mono" title={running}>
            {running
              ? running.replace(/@sha256:([0-9a-f]{7})[0-9a-f]+/, "@$1")
              : "built from source"}
          </span>
          {image.differs && !image.failed && (
            <span className="truncate text-mut" title={image.next}>
              next deploy uses{" "}
              <span className="font-mono text-sec">
                {shortImage(image.next)}
              </span>
            </span>
          )}
        </span>
        <Chevron />
      </Link>
      {service.stateful && (
        <Link to={settings} params={params} hash="backups" className={factRow}>
          <FactLabel>Backups</FactLabel>
          <BackupsFact serviceRef={ref} />
          <Chevron />
        </Link>
      )}
      <Link
        to="/$org/$project/$environment/$service/monitor/resources"
        params={params}
        title="CPU and memory, latest sample against the limit"
        className={factRow}
      >
        <FactLabel>Resources</FactLabel>
        <span className="truncate">
          <CpuUsage service={service} />
          <span className="text-mut"> · </span>
          <MemoryUsage service={service} />
        </span>
        <Chevron />
      </Link>
      <Link to={settings} params={params} hash="running" className={factRow}>
        <FactLabel>Runs on</FactLabel>
        <span className="truncate">
          <span className="font-mono">:{listenPort(service)}</span>
          {(server || serverDown) && (
            <>
              {" "}
              <span className="text-mut">on</span>{" "}
              <span className="font-mono">{server || "its server"}</span>
              {serverDown && (
                <>
                  {" "}
                  <StateText state={serverDown} />
                </>
              )}
            </>
          )}
        </span>
        <Chevron />
      </Link>
      {service.start_command && !service.template && (
        <Link to={settings} params={params} hash="running" className={factRow}>
          <FactLabel>Start command</FactLabel>
          <code className="truncate font-mono" title={service.start_command}>
            {service.start_command}
          </code>
          <Chevron />
        </Link>
      )}
      {repo && (
        <a
          href={treeURL(repo)}
          target="_blank"
          rel="noreferrer"
          title="Open the repository"
          className={factRow}
        >
          <FactLabel>Repository</FactLabel>
          <span className="truncate font-mono">
            {repo.repo} · {repo.branch}
            {repo.dir && ` · ${repo.dir}`}
          </span>
          <Chevron />
        </a>
      )}
      {service.from_template && (
        <Link to={settings} params={params} hash="source" className={factRow}>
          <FactLabel>Template</FactLabel>
          <span className="truncate">
            {service.from_template.name}{" "}
            <span className="text-mut">r{service.from_template.revision}</span>
          </span>
          <Chevron />
        </Link>
      )}
      <UptimeFact serviceRef={ref} className={factRow} />
      <VisitorsFact serviceRef={ref} className={factRow} />
    </div>
  );
}

/** One sentence on what the service is doing and what happens next. */
export function StatusSentence({ view }: { view: ServiceView }) {
  const org = useOrg();
  const mayDeploy = useCanDeploy(refOf(view.service));
  const { service, deploying, latest_release: latest } = view;
  const releaseLink = (number: number, text: string) => (
    <Link
      to="/$org/$project/$environment/$service/releases/$number"
      params={{ org, ...refOf(service), number: String(number) }}
      className="text-inherit underline decoration-faint underline-offset-2 hover:decoration-current"
    >
      {text}
    </Link>
  );
  const { status } = service;
  const serving = service.active_release;
  const mut = (text: string) => <span className="text-mut">{text}</span>;
  // (ADR 0071): the likely cause, and the way to the evidence.
  const liveCause = (kind: "crash_loop" | "unhealthy") => {
    const d = view.active_release?.diagnosis;
    if (!d || d.kind !== kind || !d.rule || !serving) return null;
    return (
      <>
        {" "}
        Likely cause: {d.summary}. {releaseLink(serving, "See why")}
      </>
    );
  };
  const mono = (text: string) => (
    <b className="font-mono font-medium">{text}</b>
  );

  let sentence: ReactNode;
  if (deploying) {
    const r = `r${deploying.number}`;
    sentence = (
      <>
        <span className="text-prog">
          <Glyph char="◐" />
        </span>{" "}
        Deploying {mono(r)}, {stepPhrase[deploying.status]}.{" "}
        {service.stopped_at
          ? mut(`Stopped: it runs again once ${r} is live.`)
          : serving
            ? mut(
                service.stateful
                  ? `r${serving} was stopped first: only one copy can use its volume at a time.`
                  : `r${serving} keeps serving until cutover. If the check fails, ${r} is stopped.`,
              )
            : mut("Nothing served yet.")}
      </>
    );
  } else if (service.stopped_at) {
    sentence = (
      <>
        <span className="text-mut">○</span> Stopped by{" "}
        {mono(service.stopped_by || "unknown")} {ago(service.stopped_at)}.{" "}
        {mut(
          `${view.domains.length ? "Its domains answer 503. " : ""}${serving ? `r${serving}, volumes` : "Volumes"} and variables are kept.`,
        )}
      </>
    );
  } else if (status.server_offline && serving && status.state !== "asleep") {
    sentence = (
      <>
        <span className="text-mut">
          <Glyph char="?" />
        </span>{" "}
        {mono(`r${serving}`)} is unknown:{" "}
        {status.server_updating
          ? `${status.server ?? "its server"} is updating.`
          : `${status.server ?? "its server"} can't be reached.`}
      </>
    );
  } else if (isCrashLooping(status)) {
    sentence = (
      <>
        <span className="text-fail">↻</span> Crash looping:{" "}
        {mono(`r${serving}`)} restarted {status.restart_count} times, last exit{" "}
        {status.exit_code}
        {healthRestarts(status)}.{" "}
        {status.oom_killed && mut(`It ${oomPhrase(status)}.`)}
        {liveCause("crash_loop")}
      </>
    );
  } else if (status.state === "crashed") {
    sentence = (
      <>
        <span className="text-fail">✕</span> {mono(`r${serving}`)}{" "}
        {status.oom_killed
          ? oomPhrase(status)
          : `crashed with exit ${status.exit_code}`}
        . {mut("Restart it, or roll back.")}
      </>
    );
  } else if (!serving) {
    sentence = (
      <>
        <span className="text-mut">○</span> Not deployed yet.{" "}
        {latest?.status === "failed" ? (
          <span className="text-mut">
            {releaseLink(
              latest.number,
              `r${latest.number} ${failurePhrase(latest)}: ${errorSummary(latest)}.`,
            )}
          </span>
        ) : (
          !latest &&
          mayDeploy && (
            <button
              type="button"
              className="text-inherit underline decoration-faint underline-offset-2 hover:decoration-current"
              onClick={() => openDeploy(refOf(service))}
            >
              Deploy it
            </button>
          )
        )}
      </>
    );
  } else if (status.state !== "running") {
    sentence = (
      <>
        <span className="text-fail">○</span> {mono(`r${serving}`)} has no
        running container. {mut("Restart it, or roll back.")}
      </>
    );
  } else if (isUnhealthy(status)) {
    sentence = (
      <>
        <span className="text-fail">✕</span> {mono(`r${serving}`)} runs but
        fails its health check
        {service.health_check_path && (
          <> {mono(`GET ${service.health_check_path}`)}</>
        )}
        {healthRestarts(status)}.{" "}
        {liveCause("unhealthy") ??
          mut("Dock restarts it, with backoff. Check its logs.")}
      </>
    );
  } else {
    const starting = status.health === "starting";
    sentence = (
      <>
        {starting ? (
          <>
            <span className="text-prog">
              <Glyph char="◐" />
            </span>{" "}
            {mono(`r${serving}`)} is starting: its health check hasn't passed
            yet.
          </>
        ) : (
          <>
            <span className="text-ok">●</span> {mono(`r${serving}`)} is serving
            {status.started_at &&
              (since(status.started_at) === "now"
                ? ", just started"
                : `, up ${since(status.started_at)}`)}
            .
          </>
        )}{" "}
        {!!status.health_restarts &&
          mut(
            `Restarted ${plural(status.health_restarts, "time")} for failing health checks.`,
          )}
      </>
    );
  }
  return (
    <p className="text-xl leading-7 font-semibold [&_.text-mut]:font-normal">
      {sentence}
    </p>
  );
}

function BackupsFact({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const runs = useQuery(queries.backups(ref)).data?.runs ?? [];
  const backups = runs.filter((r) => r.operation === "backup");
  const last = backups.find((r) => r.status === "succeeded");
  const failed = backups[0]?.status === "failed" ? backups[0] : undefined;
  return (
    <span className="truncate">
      {failed && (
        <span className="text-fail">
          latest failed {ago(failed.started_at)}
          {" · "}
        </span>
      )}
      <span className={last?.finished_at ? "" : "text-mut"}>
        {last?.finished_at ? `last good ${ago(last.finished_at)}` : "none yet"}
      </span>
    </span>
  );
}

const actionRow = "ml-auto flex flex-wrap items-center gap-2 py-2";
const actionNote = "order-2 basis-full pb-2 text-right text-xs";

/**
 * The header's actions (ADR 0099): Restart (Start while stopped) and
 * Deploy, with keys and CLI equivalents, then one "···" menu with every
 * other action in a fixed order: roll back and stop, connect, then
 * rename, and archive in red (admins). Stop, roll back and archive ask
 * first, and restart does in production. While changes wait to apply,
 * Apply, on a line under them, is the primary. Stop and Start have no key (S opens
 * Settings, see ServiceBar). A line under the bar says why actions wait.
 */
export function Actions({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const navigate = useNavigate();
  const isAdmin = useIsAdmin();
  const onDeploy = () => openDeploy(ref);
  const { service, deploying, latest_release: latest } = useService(ref);
  const production = useEnvironment(ref).environment.kind === "production";
  const releases = useReleases(ref);
  const denied = useWhyNot("deploy", ref);
  const mayDeploy = denied === undefined;
  const shared = useIsSharedDatabase(ref.project);
  const sharing = shared && ref.service === ref.project && isAdmin;
  // Other pages have an N of their own.
  const connectKey = useServicePlace() === serviceTabs[0];
  const connectProject = () =>
    openCreate({
      kind: "connect",
      database: ref.project,
      environment: ref.environment,
    });
  const waiting = useChanges(ref).count > 0;
  const restart = useRestartService();
  const client = useQueryClient();
  const rollback = useRollback();
  const stop = useStopService();
  const start = useStartService();
  const target = rollbackTarget(releases);
  const [confirming, setConfirming] = useState<
    "rollback" | "stop" | "rename" | "archive" | "restart" | null
  >(null);
  const stopped = !!service.stopped_at;
  const wake = useWakeEnvironment();
  const envRef = { project: ref.project, environment: ref.environment };
  const wakeButton = service.status.state === "asleep" && (
    <Act
      cli={sleepCli("wake", envRef)}
      disabled={wake.isPending}
      title={`Start every service of ${ref.environment} again`}
      onClick={() => wake.mutate(envRef)}
    >
      {wake.isPending ? "Waking" : "Wake"}
    </Act>
  );
  const blocked = useDeployBlock(ref);
  const busy =
    blocked ?? (deploying ? `r${deploying.number} is deploying` : undefined);
  const flags = `-s ${ref.service} -e ${ref.environment}`;
  const doRestart = () =>
    restart.mutate(
      { ref },
      {
        onSuccess: (r) => {
          notify(`Restarting ${ref.service}…`, "info");
          setConfirming(null);
          watchQuery(
            client,
            queries.overview(ref.project).queryKey,
            (overview) => restartSettled(r.number, findService(overview, ref)),
          );
        },
      },
    );
  const restartSettled = (number: number, view: ServiceView | undefined) => {
    if (!view) return true;
    const { service, latest_release: latest } = view;
    const health = service.status.health;
    if (service.active_release === number && health !== "starting") {
      notify(
        health === "unhealthy"
          ? `r${number} runs but fails its health check`
          : `r${number} serving`,
        health === "unhealthy" ? "fail" : "ok",
      );
      return true;
    }
    if (latest?.number !== number) return false;
    if (latest.status === "canceled") return true;
    if (latest.status !== "failed") return false;
    notify(
      `r${number} ${failurePhrase(latest)}${service.active_release ? `, r${service.active_release} still serving` : ""}`,
      "fail",
      {
        label: "See why",
        run: () =>
          navigate({
            to: "/$org/$project/$environment/$service/releases/$number",
            params: { org, ...ref, number: String(number) },
          }),
      },
    );
    return true;
  };
  const askRestart = () =>
    production ? setConfirming("restart") : doRestart();

  const canDeploy = mayDeploy && !blocked;
  const canRestart =
    !!service.active_release && !stopped && !busy && !restart.isPending;
  const canRollback = !!target && !busy && !rollback.isPending;
  const canStop = !!service.active_release && !busy && !stop.isPending;
  const canStart = !busy && !start.isPending;

  const shortcuts: Shortcut[] = [
    ...(sharing && connectKey
      ? [{ key: "n", label: "connect project", run: connectProject }]
      : []),
    {
      key: "d",
      label: "deploy",
      disabled: !canDeploy,
      run: onDeploy,
    },
    ...(!stopped && service.active_release
      ? [
          {
            key: "r",
            label: "restart",
            disabled: !canRestart,
            run: askRestart,
          },
        ]
      : []),
    ...(target
      ? [
          {
            key: "b",
            label: "roll back",
            disabled: !canRollback,
            run: () => setConfirming("rollback"),
          },
        ]
      : []),
  ];
  useShortcuts(mayDeploy ? shortcuts : []);

  const connectable = service.port > 0 && !service.template && !!latest;
  const [connecting, setConnecting] = useState(false);
  const connectDialog = connecting && (
    <Dialog
      title={`Connect to ${ref.service} from your machine`}
      onClose={() => setConnecting(false)}
    >
      <ConnectHint serviceRef={ref} />
    </Dialog>
  );
  const statusCli = `dock status ${flags}`;
  const copyCli = async (cli: string) => {
    if (await copyText(cli)) notify("Copied the command", "info");
  };

  // saying why and what would allow it (ADR 0080).
  if (denied) {
    return (
      <>
        <div className={actionRow}>
          {wakeButton}
          {!stopped && service.active_release && (
            <Act cli={`dock restart ${flags}`} disabled title={denied}>
              Restart <kbd>R</kbd>
            </Act>
          )}
          <Act cli={`dock deploy ${flags}`} disabled title={denied}>
            Deploy <kbd>D</kbd>
          </Act>
          {connectDialog}
          <MoreMenu>
            {(close) => (
              <>
                {connectable && (
                  <MoreItem close={close} onClick={() => setConnecting(true)}>
                    Connect from your machine
                  </MoreItem>
                )}
                <MoreItem
                  close={close}
                  cli={statusCli}
                  onClick={() => copyCli(statusCli)}
                >
                  Copy CLI command
                </MoreItem>
              </>
            )}
          </MoreMenu>
        </div>
        <p className={`${actionNote} text-mut`}>{denied}</p>
      </>
    );
  }

  const close = () => setConfirming(null);
  const problem = confirming ? null : (restart.error ?? start.error);
  const asking =
    confirming === "restart" ? (
      <Confirm
        title={`Restart ${ref.service} in ${ref.environment}?`}
        action={`Restart ${ref.service}`}
        cli={`dock restart ${flags}`}
        pending={!canRestart}
        error={restart.error}
        onConfirm={doRestart}
        onCancel={() => {
          restart.reset();
          close();
        }}
      >
        {service.stateful ? (
          <>
            A new release with r{service.active_release}'s image and config.{" "}
            <b>
              {ref.service} is down for a few seconds while r
              {service.active_release} stops
            </b>
            : only one copy can use its volume at a time.
          </>
        ) : (
          <>
            A new release with r{service.active_release}'s image and config
            starts next to r{service.active_release} and takes over once it
            passes its health check. {ref.service} stays reachable.
          </>
        )}
      </Confirm>
    ) : confirming === "stop" ? (
      <Confirm
        title={`Stop ${ref.service} in ${ref.environment}?`}
        action={`Stop ${ref.service}`}
        cli={`dock service stop ${ref.service} -e ${ref.environment}`}
        danger
        pending={!canStop}
        error={stop.error}
        onConfirm={() => stop.mutate(ref, { onSuccess: close })}
        onCancel={() => {
          stop.reset();
          close();
        }}
      >
        Its container is removed and its domains answer 503 until you start it
        again. Volumes and releases are kept.
      </Confirm>
    ) : confirming === "rename" ? (
      <Suspense>
        <RenameService serviceRef={ref} onClose={close} />
      </Suspense>
    ) : confirming === "archive" ? (
      <ArchiveConfirm serviceRef={ref} onCancel={close} />
    ) : confirming === "rollback" && target ? (
      <RollbackConfirm
        serviceRef={ref}
        target={target}
        serving={releases.find((r) => r.status === "active")}
        blocked={!!busy}
        onDone={close}
      />
    ) : null;

  return (
    <>
      <div className={actionRow}>
        {asking}
        {wakeButton}
        {sharing && (
          <Act
            primary={!waiting && !stopped}
            cli={`dock db connect ${ref.project} -p <project>`}
            onClick={connectProject}
          >
            Connect project {connectKey && <kbd>N</kbd>}
          </Act>
        )}
        {stopped ? (
          <Act
            primary={!waiting}
            cli={`dock service start ${ref.service} -e ${ref.environment}`}
            disabled={!canStart}
            title={busy ?? "Start a copy of the active release"}
            onClick={() => start.mutate(ref)}
          >
            Start
          </Act>
        ) : (
          service.active_release && (
            <Act
              cli={`dock restart ${flags}`}
              disabled={!canRestart}
              title={busy ?? "Start a copy of the active release"}
              onClick={askRestart}
            >
              Restart <kbd>R</kbd>
            </Act>
          )
        )}
        {deploying && (
          <CancelDeploy serviceRef={ref} number={deploying.number} shortcut />
        )}
        <Act
          primary={!waiting && !stopped && !sharing}
          cli={`dock deploy [dir | --image ${service.image || "<image>"}] ${flags}`}
          disabled={!canDeploy}
          title={
            blocked ??
            (waiting
              ? "Apply is the next step; a deploy also takes the changes waiting to apply live"
              : "A folder, an image or the GitHub branch; or drop a folder here")
          }
          onClick={onDeploy}
        >
          Deploy <kbd>D</kbd>
        </Act>
        {connectDialog}
        <MoreMenu>
          {(close) => (
            <>
              {target && (
                <MoreItem
                  close={close}
                  keyHint="B"
                  disabled={!canRollback}
                  cli={
                    busy ??
                    `dock rollback ${target.number} ${flags}: r${target.number} is the last release that served and differs from the one serving now`
                  }
                  onClick={() => setConfirming("rollback")}
                >
                  Roll back to r{target.number}
                </MoreItem>
              )}
              {!stopped && service.active_release && (
                <MoreItem
                  close={close}
                  disabled={!canStop}
                  cli={
                    busy ??
                    `dock service stop ${ref.service} -e ${ref.environment}: removes its container; domains answer 503`
                  }
                  onClick={() => setConfirming("stop")}
                >
                  Stop
                </MoreItem>
              )}
              {(target || (!stopped && service.active_release)) && (
                <MoreSeparator />
              )}
              {connectable && (
                <MoreItem close={close} onClick={() => setConnecting(true)}>
                  Connect from your machine
                </MoreItem>
              )}
              <MoreItem
                close={close}
                cli={statusCli}
                onClick={() => copyCli(statusCli)}
              >
                Copy CLI command
              </MoreItem>
              {isAdmin && (
                <>
                  <MoreSeparator />
                  {!shared && (
                    <MoreItem
                      close={close}
                      disabled={!!busy}
                      cli={
                        busy ??
                        `dock service rename ${ref.service} <new> -e ${ref.environment}`
                      }
                      onClick={() => setConfirming("rename")}
                    >
                      Rename or move…
                    </MoreItem>
                  )}
                  <MoreItem
                    close={close}
                    danger
                    cli={`dock service archive ${ref.service} -e ${ref.environment}`}
                    onClick={() => setConfirming("archive")}
                  >
                    Archive {ref.service}…
                  </MoreItem>
                </>
              )}
            </>
          )}
        </MoreMenu>
      </div>
      <div className="order-2 flex basis-full justify-end pb-2 empty:hidden">
        <ApplyControl env={envPath(ref)} service={ref.service} />
      </div>
      {(blocked || problem) && (
        <p className={actionNote}>
          {blocked && <DeployBlocked env={ref} reason={blocked} />}{" "}
          <ErrorText error={problem} />
        </p>
      )}
    </>
  );
}
