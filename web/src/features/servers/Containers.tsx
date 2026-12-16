import { Link } from "@tanstack/react-router";
import { Fragment, useMemo, useState } from "react";
import type { components } from "../../api/schema";
import { LOG_CAP, useLineStream } from "../../data/live";
import type { Server, ServerService } from "../../data/types";
import { useOrg } from "../../shell/location";
import { clockSec, pct, size } from "../../ui/format";
import { Act, Confirm, ErrorText, Panel, StateText } from "../../ui/kit";
import { containerState, type State } from "../../ui/status";
import { CpuUsage, MemoryUsage } from "../service/Usage";
import {
  type ContainerAction,
  type ServerContainer,
  type ServerContainers,
  useContainerAction,
} from "./inventory";

type Group = "services" | "dock" | "other";

const groupNames: Record<Group, string> = {
  services: "Services",
  dock: "Dock",
  other: "Not Dock's",
};

/** Which group a container is listed in; a service's sidecar is Dock's. */
export function groupOf(c: ServerContainer): Group {
  if (c.owner === "service") return c.role ? "dock" : "services";
  return c.owner === "dock" ? "dock" : "other";
}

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
 * Start or Stop, Restart and Remove when `list.actions`; otherwise the
 * buttons are off and say why.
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
  const counts: Record<Group, number> = {
    services: services.length,
    dock: groups.dock.length,
    other: groups.other.length,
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
                {g ? counts[g] : counts.services + counts.dock + counts.other}
              </span>
            </button>
          ))}
        </fieldset>
        <span className="ml-auto font-mono text-xs text-mut">
          dock server containers {server.name}
        </span>
      </div>
      <ErrorText error={error ?? act.error} />
      <Panel>
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Image</th>
              <th>State</th>
              <th>CPU</th>
              <th>Memory</th>
              <th>Ports</th>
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
              <GroupHead name={groupNames.dock} empty={!groups.dock.length} />
            )}
            {shown("dock") &&
              groups.dock.map((c) => (
                <tr key={c.id}>
                  <td>
                    {c.role === "sidecar"
                      ? `sidecar of ${c.service ?? "a service"}`
                      : c.role}{" "}
                    <span className="font-mono text-mut">{c.name}</span>
                  </td>
                  <ContainerCells container={c} />
                  <td className="w-full" />
                </tr>
              ))}
            {shown("other") && (
              <GroupHead
                name={groupNames.other}
                empty={!groups.other.length}
                note={blocked}
              />
            )}
            {shown("other") &&
              groups.other.map((c) => (
                <Fragment key={c.id}>
                  <tr>
                    <td className="font-mono">
                      {c.name}
                      {c.owner === "another_install" && (
                        <span className="font-sans text-mut">
                          {" "}
                          another Dock install's
                        </span>
                      )}
                    </td>
                    <ContainerCells container={c} />
                    <td className="w-full">
                      {c.owner === "none" && (
                        <span className="flex gap-1.5">
                          <Act
                            small
                            aria-expanded={logs === c.id}
                            disabled={!!blocked}
                            cli={`dock server container logs ${server.name} ${c.name}`}
                            onClick={() => setLogs(logs === c.id ? null : c.id)}
                          >
                            Logs
                          </Act>
                          {c.state === "running" ? (
                            <>
                              <Act
                                small
                                disabled={!!blocked || act.isPending}
                                cli={`dock server container restart ${server.name} ${c.name}`}
                                onClick={() => run(c, "restart")}
                              >
                                Restart
                              </Act>
                              <Act
                                small
                                disabled={!!blocked || act.isPending}
                                cli={`dock server container stop ${server.name} ${c.name}`}
                                onClick={() => run(c, "stop")}
                              >
                                Stop
                              </Act>
                            </>
                          ) : (
                            <>
                              <Act
                                small
                                disabled={!!blocked || act.isPending}
                                cli={`dock server container start ${server.name} ${c.name}`}
                                onClick={() => run(c, "start")}
                              >
                                Start
                              </Act>
                              <Act
                                small
                                danger
                                disabled={!!blocked || act.isPending}
                                cli={`dock server container rm ${server.name} ${c.name}`}
                                onClick={() => setRemoving(c)}
                              >
                                Remove
                              </Act>
                            </>
                          )}
                        </span>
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
function ImageCell({ image }: { image: string | undefined }) {
  const shown = image?.startsWith("sha256:") ? image.slice(0, 19) : image;
  return (
    <td className="max-w-56 truncate font-mono text-mut" title={image}>
      {shown}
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
      <td className="font-mono">{u ? pct(u.cpu_percent) : ""}</td>
      <td className="font-mono">
        {u && size(u.memory_bytes)}
        {u?.memory_limit_bytes ? (
          <span className="text-mut"> / {size(u.memory_limit_bytes)}</span>
        ) : null}
      </td>
      <td className="font-mono">{ports(c)}</td>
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
      <td>
        <Link
          to="/$org/$project/$environment/$service/metrics"
          params={{
            org,
            project: s.project,
            environment: s.environment,
            service: s.name,
          }}
        >
          {s.name}
        </Link>{" "}
        <span className="font-mono text-mut">
          {s.project}/{s.environment}
        </span>
      </td>
      <ImageCell image={c?.image} />
      <td>
        <StateText state={containerState(s)} />
      </td>
      <td className="font-mono">
        <CpuUsage service={s} />
      </td>
      <td className="font-mono">
        <MemoryUsage service={s} />
      </td>
      <td className="font-mono">{c && ports(c)}</td>
      <td className="w-full" />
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
  const stream = useLineStream<LogLine>(
    `/api/v1/servers/${encodeURIComponent(server)}/containers/${c.id}/logs?follow=${c.state === "running"}&tail=200`,
    (line, n) => ({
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
