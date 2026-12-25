import { Link } from "@tanstack/react-router";
import { Fragment, type ReactNode, useMemo, useState } from "react";
import type { components } from "../../api/schema";
import { useLineStream } from "../../data/live";
import { LOG_CAP } from "../../data/logsPath";
import type { Server, ServerService } from "../../data/types";
import { useOrg } from "../../shell/location";
import { clockSec, pct, size } from "../../ui/format";
import {
  Act,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  Panel,
  StateText,
} from "../../ui/kit";
import { containerState, type State } from "../../ui/status";
import { CpuUsage, MemoryUsage } from "../service/Usage";
import { LiveNote } from "../stats/parts";
import {
  type ContainerAction,
  type Group,
  groupOf,
  removable,
  type ServerContainer,
  type ServerContainers,
  useContainerAction,
  useLiveContainers,
} from "./inventory";

const groupNames: Record<Group, string> = {
  services: "Services",
  dock: "Dock",
  other: "Not Dock's",
};

const dockerStates: Record<string, State> = {
  running: { tone: "ok", glyph: "●", label: "running" },
  restarting: { tone: "warn", glyph: "↻", label: "restarting" },
  paused: { tone: "warn", glyph: "○", label: "paused" },
  dead: { tone: "fail", glyph: "✕", label: "dead" },
};

const stateOf = (c: ServerContainer): State => ({
  ...(dockerStates[c.state] ?? { tone: "mut", glyph: "○" }),
  label: c.status
    ? c.status.charAt(0).toLowerCase() + c.status.slice(1)
    : c.state,
});

/** States a container is stopped or restarted in, and started in. */
const stoppable = ["running", "restarting", "paused"];
const startable = ["created", "exited"];

const ports = (c: ServerContainer) =>
  (c.ports ?? [])
    .map(
      (p) =>
        `${p.host_ip ? `${p.host_ip}:` : ""}${p.host_port}→${p.container_port}/${p.protocol}`,
    )
    .join(" ");

/**
 * Every container on a server in three groups (ADR 2026-12-16-server-
 * containers): its services (from the server's own list, so a stopped
 * one shows too, with the image and ports of its running container),
 * Dock's own, and the rest. Containers Dock doesn't manage get Logs,
 * Start and a `···` when `list.actions`; otherwise the buttons are off
 * and the group says why. Mounted while its fold is open, it keeps
 * the list live over one stream.
 */
export default function Containers({
  server,
  services,
  list,
  error,
}: {
  server: Server;
  services: ServerService[];
  list: ServerContainers | undefined;
  error: Error | null;
}) {
  const [only, setOnly] = useState<Group | null>(null);
  const [logs, setLogs] = useState<string | null>(null);
  const [removing, setRemoving] = useState<ServerContainer | null>(null);
  const act = useContainerAction(server.name);
  const online = server.status === "online";
  const live = useLiveContainers(server.name, online);
  const containers = list?.containers ?? [];
  const groups = useMemo(() => {
    const out: Record<Group, ServerContainer[]> = {
      services: [],
      dock: [],
      other: [],
    };
    for (const c of containers) out[groupOf(c)].push(c);
    return out;
  }, [containers]);
  const ofService = useMemo(
    () =>
      new Map(
        groups.services.map((c) => [
          `${c.project}/${c.environment}/${c.service}`,
          c,
        ]),
      ),
    [groups.services],
  );
  const counts: Record<Group, number | undefined> = {
    services: services.length,
    dock: list && groups.dock.length,
    other: list && groups.other.length,
  };
  const shown = (g: Group) => only === null || only === g;
  const run = (c: ServerContainer, action: ContainerAction) =>
    act.mutate(
      { id: c.id, action },
      { onSuccess: () => action === "remove" && setRemoving(null) },
    );
  const blocked = list && !list.actions ? list.actions_blocked : undefined;

  return (
    <>
      <div className="flex flex-wrap items-center gap-3">
        <fieldset className="seg" aria-label="Show">
          {([null, "services", "dock", "other"] as const).map((g) => (
            <button
              key={g ?? "all"}
              type="button"
              aria-pressed={only === g}
              onClick={() => setOnly(g)}
            >
              {g ? groupNames[g] : "All"}{" "}
              <span className="ml-1 text-mut">
                {g
                  ? counts[g]
                  : list &&
                    services.length + groups.dock.length + groups.other.length}
              </span>
            </button>
          ))}
        </fieldset>
        {online && <LiveNote state={live} />}
      </div>
      <ErrorText error={error} />
      <ErrorText error={act.error} />
      <Panel>
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th className="max-md:hidden">Image</th>
              <th>State</th>
              <th className="text-right max-sm:hidden">CPU</th>
              <th className="text-right max-sm:hidden">Memory</th>
              <th className="max-lg:hidden">Ports</th>
              <th>
                <span className="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {shown("services") && (
              <GroupHead name={groupNames.services} empty={!services.length} />
            )}
            {shown("services") &&
              services.map((s) => (
                <ServiceRow
                  key={`${s.project}/${s.environment}/${s.name}`}
                  service={s}
                  container={ofService.get(
                    `${s.project}/${s.environment}/${s.name}`,
                  )}
                />
              ))}
            {shown("dock") && (
              <GroupHead
                name={groupNames.dock}
                empty={!!list && !groups.dock.length}
              />
            )}
            {shown("dock") &&
              groups.dock.map((c) => (
                <tr key={c.id}>
                  <td className={nameCell}>
                    {c.role === "sidecar"
                      ? `sidecar of ${c.service ?? "a service"}`
                      : c.role}{" "}
                    <span className="font-mono text-mut">{c.name}</span>
                    <UnderName container={c} usage={usageWords(c)} />
                  </td>
                  <ContainerCells container={c} />
                  <td className="sm:w-full" />
                </tr>
              ))}
            {shown("other") && (
              <GroupHead
                name={groupNames.other}
                empty={!!list && !groups.other.length}
                note={blocked}
              />
            )}
            {shown("other") &&
              groups.other.map((c) => (
                <Fragment key={c.id}>
                  <tr>
                    <td className={`font-mono ${nameCell}`}>
                      {c.name}
                      {c.owner === "another_install" && (
                        <span className="font-sans text-mut">
                          {" "}
                          another Dock install's
                        </span>
                      )}
                      <UnderName container={c} usage={usageWords(c)} />
                    </td>
                    <ContainerCells container={c} />
                    <td className="text-right sm:w-full">
                      {c.owner === "none" && (
                        <ForeignActions
                          server={server.name}
                          container={c}
                          blocked={!!blocked}
                          pending={act.isPending}
                          logsOpen={logs === c.id}
                          onLogs={() => setLogs(logs === c.id ? null : c.id)}
                          onRun={(action) => run(c, action)}
                          onRemove={() => {
                            act.reset();
                            setRemoving(c);
                          }}
                        />
                      )}
                    </td>
                  </tr>
                  {logs === c.id && (
                    <tr>
                      <td colSpan={7}>
                        <ContainerLogs server={server.name} container={c} />
                      </td>
                    </tr>
                  )}
                </Fragment>
              ))}
          </tbody>
        </table>
      </Panel>
      {removing && (
        <Confirm
          action={`Remove ${removing.name}`}
          danger
          cli={`dock server container rm ${server.name} ${removing.name}`}
          pending={act.isPending}
          error={act.error}
          onConfirm={() => run(removing, "remove")}
          onCancel={() => setRemoving(null)}
        >
          Removes the stopped container <b>{removing.name}</b> ({removing.image}
          ) from {server.name}. Its volumes stay.
        </Confirm>
      )}
    </>
  );
}

/** The name's cell: on a phone it takes the width the hidden columns leave. */
const nameCell =
  "max-sm:w-full max-sm:min-w-40 max-sm:wrap-anywhere max-sm:whitespace-normal";

/**
 * What can be done to a container Dock doesn't manage: Logs, and Start for
 * a stopped one; Restart, Stop and Remove in its `···`.
 */
function ForeignActions({
  server,
  container: c,
  blocked,
  pending,
  logsOpen,
  onLogs,
  onRun,
  onRemove,
}: {
  server: string;
  container: ServerContainer;
  blocked: boolean;
  pending: boolean;
  logsOpen: boolean;
  onLogs: () => void;
  onRun: (action: ContainerAction) => void;
  onRemove: () => void;
}) {
  const cli = (verb: string) =>
    `dock server container ${verb} ${server} ${c.name}`;
  const off = blocked || pending;
  const runs = stoppable.includes(c.state);
  const removes = removable.includes(c.state);
  return (
    <span className="inline-flex gap-1.5">
      {startable.includes(c.state) && (
        <Act
          small
          aria-label={`Start ${c.name}`}
          disabled={off}
          cli={cli("start")}
          onClick={() => onRun("start")}
        >
          Start
        </Act>
      )}
      <Act
        small
        aria-expanded={logsOpen}
        aria-label={`Logs of ${c.name}`}
        disabled={blocked}
        cli={cli("logs")}
        onClick={onLogs}
      >
        Logs
      </Act>
      {(runs || removes) && (
        <MoreMenu label={`More for ${c.name}`}>
          {(close) => (
            <>
              {runs && (
                <>
                  <MoreItem
                    close={close}
                    disabled={off}
                    cli={cli("restart")}
                    onClick={() => onRun("restart")}
                  >
                    Restart
                  </MoreItem>
                  <MoreItem
                    close={close}
                    disabled={off}
                    cli={cli("stop")}
                    onClick={() => onRun("stop")}
                  >
                    Stop
                  </MoreItem>
                </>
              )}
              {removes && (
                <MoreItem
                  close={close}
                  danger
                  disabled={off}
                  cli={cli("rm")}
                  onClick={onRemove}
                >
                  Remove…
                </MoreItem>
              )}
            </>
          )}
        </MoreMenu>
      )}
    </span>
  );
}

function GroupHead({
  name,
  empty,
  note,
}: {
  name: string;
  empty: boolean;
  note?: string;
}) {
  return (
    <tr>
      <td colSpan={7} className="pt-4 text-xs font-semibold text-sec">
        {name}
        {empty && <span className="font-normal text-mut"> none</span>}
        {note && !empty && (
          <span className="ml-2 font-normal text-mut">{note}</span>
        )}
      </td>
    </tr>
  );
}

/** An image as created: a name, or an image ID cut to 12 hex digits. */
const imageWords = (image: string | undefined) =>
  image?.startsWith("sha256:") ? image.slice(0, 19) : image;

const usageWords = ({ usage: u }: ServerContainer) =>
  u && `${pct(u.cpu_percent)} CPU · ${size(u.memory_bytes)}`;

/** What the columns a narrow screen hides say, under the container's name. */
function UnderName({
  container: c,
  usage,
}: {
  container: ServerContainer | undefined;
  usage: ReactNode;
}) {
  return (
    <span className="block text-2xs text-mut lg:hidden">
      {c?.image && (
        <span className="block font-mono md:hidden">{imageWords(c.image)}</span>
      )}
      {usage && <span className="block sm:hidden">{usage}</span>}
      {c && ports(c) && <span className="block font-mono">{ports(c)}</span>}
    </span>
  );
}

function ImageCell({ image }: { image: string | undefined }) {
  return (
    <td
      className="max-w-56 truncate font-mono text-mut max-md:hidden"
      title={image}
    >
      {imageWords(image)}
    </td>
  );
}

function ContainerCells({ container: c }: { container: ServerContainer }) {
  const u = c.usage;
  return (
    <>
      <ImageCell image={c.image} />
      <td>
        <StateText state={stateOf(c)} />
      </td>
      <td className="text-right font-mono max-sm:hidden">
        {u ? pct(u.cpu_percent) : ""}
      </td>
      <td className="text-right font-mono max-sm:hidden">
        {u && size(u.memory_bytes)}
        {u?.memory_limit_bytes ? (
          <span className="text-mut"> / {size(u.memory_limit_bytes)}</span>
        ) : null}
      </td>
      <td className="font-mono max-lg:hidden">{ports(c)}</td>
    </>
  );
}

function ServiceRow({
  service: s,
  container: c,
}: {
  service: ServerService;
  container: ServerContainer | undefined;
}) {
  const org = useOrg();
  return (
    <tr>
      <td className={nameCell}>
        <Link
          to="/$org/$project/$environment/$service/monitor/resources"
          params={{
            org,
            project: s.project,
            environment: s.environment,
            service: s.name,
          }}
        >
          {s.name}
        </Link>{" "}
        <span className="font-mono text-mut max-sm:block max-sm:text-2xs">
          {s.project}/{s.environment}
        </span>
        <UnderName
          container={c}
          usage={
            <>
              <CpuUsage service={s} /> · <MemoryUsage service={s} />
            </>
          }
        />
      </td>
      <ImageCell image={c?.image} />
      <td>
        <StateText state={containerState(s)} />
      </td>
      <td className="text-right font-mono max-sm:hidden">
        <CpuUsage service={s} />
      </td>
      <td className="text-right font-mono max-sm:hidden">
        <MemoryUsage service={s} />
      </td>
      <td className="font-mono max-lg:hidden">{c && ports(c)}</td>
      <td className="sm:w-full" />
    </tr>
  );
}

type LogLine = components["schemas"]["LogLine"];

function ContainerLogs({
  server,
  container: c,
}: {
  server: string;
  container: ServerContainer;
}) {
  const [follow] = useState(c.state === "running");
  const stream = useLineStream<LogLine>(
    `/api/v1/servers/${encodeURIComponent(server)}/containers/${c.id}/logs?follow=${follow}&tail=200`,
    (line, n) => ({
      n,
      key: `${c.id}:${n}`,
      time: line.time,
      stream: line.stream,
      text: line.text,
    }),
  );
  return (
    <div className="flex flex-col gap-1.5">
      <span className="text-xs text-mut">
        {c.name}: last 200 lines{stream.live ? ", following" : ""}
        {stream.lines.length >= LOG_CAP && `, newest ${LOG_CAP} kept`}
      </span>
      <ErrorText error={stream.error ? new Error(stream.error) : null} />
      <pre className="max-h-72 overflow-auto bg-panel p-2 font-mono text-xs leading-relaxed whitespace-pre-wrap text-sec">
        {stream.lines.length === 0
          ? "No output."
          : stream.lines
              .toReversed()
              .map((l) => `${l.time ? `${clockSec(l.time)} ` : ""}${l.text}`)
              .join("\n")}
      </pre>
    </div>
  );
}
