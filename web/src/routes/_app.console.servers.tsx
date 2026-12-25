import { createFileRoute, Link } from "@tanstack/react-router";
import { Fragment, memo, useState } from "react";
import { queries, useServers } from "../data/queries";
import type { Server } from "../data/types";
import { usePlatformOpenAlerts } from "../features/alerts/data";
import { ConsoleTabs } from "../features/console/ConsoleTabs";
import { AddServer } from "../features/servers/AddServer";
import {
  environmentsHere,
  needsLook,
  serverNotes,
} from "../features/servers/notes";
import { statusTitle, useControlPlaneVersion } from "../features/servers/parts";
import { useShortcuts } from "../shell/keys";
import { pct, size } from "../ui/format";
import { Act, Glyph, Page, PageBar, Panel } from "../ui/kit";
import { serverState, type Tone, toneText } from "../ui/status";

// Every server: what runs on it now and how full it is. One that needs a
// look comes first and says why under its name. Add servers (N), and open
// one for the rest. The list carries each server's latest sample; usage and
// server status events keep it current.
export const Route = createFileRoute("/_app/console/servers")({
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(queries.session()),
      queryClient.ensureQueryData(queries.servers()),
    ]),
  component: Tabbed,
});

function Tabbed() {
  return (
    <ConsoleTabs>
      <Servers />
    </ConsoleTabs>
  );
}

function Servers() {
  const servers = useServers();
  const controlPlane = useControlPlaneVersion();
  const [adding, setAdding] = useState(false);
  const alerts = usePlatformOpenAlerts().filter((a) => a.kind === "memory");
  const live = servers.filter((s) => s.status !== "revoked");
  const rows = servers.map((server) => ({
    server,
    full:
      server.status === "online" &&
      alerts.some((a) => a.server === server.name),
    alone: live.length === 1 && live[0] === server,
    controlPlane,
  }));
  const look = rows.filter((r) => needsLook(serverNotes(r.server, r)));

  useShortcuts([{ key: "n", label: "add server", run: () => setAdding(true) }]);

  return (
    <>
      <PageBar
        title="Servers"
        after={
          controlPlane && (
            <span className="font-mono text-xs text-mut max-sm:hidden">
              dock {controlPlane}
            </span>
          )
        }
        actions={
          <Act primary cli="dock server add" onClick={() => setAdding(true)}>
            Add server <kbd>N</kbd>
          </Act>
        }
      />
      <Page>
        {adding && <AddServer onClose={() => setAdding(false)} />}
        <Panel className="@container">
          <table>
            <thead>
              <tr>
                <th className="pr-5">
                  <span className="pl-[22px]">Server</span>
                </th>
                <th className="pr-5 @max-[520px]:hidden">Environments</th>
                <th className="pr-5 text-right @max-[560px]:hidden">CPU</th>
                <th className="pr-5 text-right">Memory</th>
                <th className="pr-5 text-right @max-[520px]:pr-0">Disk</th>
                <th className="@max-[520px]:hidden" aria-hidden />
              </tr>
            </thead>
            <tbody>
              {[...look, ...rows.filter((r) => !look.includes(r))].map((r) => (
                <ServerRow key={r.server.id} {...r} />
              ))}
            </tbody>
          </table>
        </Panel>
      </Page>
    </>
  );
}

const ServerRow = memo(function ServerRow({
  server: s,
  full,
  alone,
  controlPlane,
}: {
  server: Server;
  full: boolean;
  alone: boolean;
  controlPlane: string;
}) {
  const notes = serverNotes(s, { controlPlane, full, alone });
  const { count, orgs, note } = environmentsHere(s);
  const state = serverState(s.status);
  const warns = s.status === "online" && needsLook(notes);
  const u = s.usage;
  const memoryTotal = u?.memory_total_bytes || s.memory_bytes;
  const cell = `pr-5 ${notes.length ? "border-b-0 pb-0" : ""}`;
  return (
    <Fragment>
      <tr id={s.name} className="row-link">
        <td className={`${cell} @max-[520px]:w-full @max-[520px]:max-w-0`}>
          <div className="flex items-baseline gap-[8px]">
            <span
              className={`w-[14px] flex-none text-center text-xs ${warns ? "text-warn" : toneText[state.tone]}`}
              title={statusTitle(s)}
            >
              <Glyph char={warns ? "▲" : (state.glyph ?? "?")} />
              <span className="sr-only">{state.label}</span>
            </span>
            <Link
              to="/console/servers/$server"
              params={{ server: s.name }}
              className="row-main max-w-[300px] truncate font-mono font-medium @max-[620px]:max-w-[170px] @max-[520px]:max-w-full"
              title={s.name}
            >
              {s.name}
            </Link>
            {s.local && (
              <span className="text-xs text-mut @max-[520px]:hidden">
                control plane
              </span>
            )}
          </div>
          {note && (
            <div className="truncate pl-[22px] text-xs text-mut @min-[520px]:hidden">
              {note}
            </div>
          )}
        </td>
        <td
          className={`${cell} w-full max-w-0 truncate text-mut @max-[520px]:hidden`}
          title={note}
        >
          {count && (
            <span className={s.environments ? "text-fg" : ""}>{count}</span>
          )}
          {orgs && ` in ${orgs}`}
          {count && note && ", "}
          {note}
        </td>
        <td className={`${cell} text-right tabular-nums @max-[560px]:hidden`}>
          <Used percent={u?.cpu_percent} of={u && String(u.cpus)} />
        </td>
        <td className={`${cell} text-right tabular-nums`}>
          <Used
            percent={
              u && memoryTotal
                ? (100 * u.memory_used_bytes) / memoryTotal
                : undefined
            }
            of={size(memoryTotal)}
            warn={full}
          />
        </td>
        <td className={`${cell} text-right tabular-nums @max-[520px]:pr-0`}>
          <Used
            percent={
              u?.disk_total_bytes
                ? (100 * u.disk_used_bytes) / u.disk_total_bytes
                : undefined
            }
            of={u && size(u.disk_total_bytes)}
          />
        </td>
        <td
          className={`row-go ${notes.length ? "border-b-0 pb-0" : ""} @max-[520px]:hidden`}
          aria-hidden
        >
          ›
        </td>
      </tr>
      {notes.length > 0 && (
        <tr>
          <td colSpan={6} className="pt-px pb-2.5 text-xs text-mut">
            {notes.map(({ tone, says, next }) => (
              <div key={says} className="pl-[22px]">
                <span className={noteText[tone]}>{says}</span> {next}
              </div>
            ))}
          </td>
        </tr>
      )}
    </Fragment>
  );
});

const noteText: Partial<Record<Tone, string>> = {
  fail: "text-fail",
  warn: "text-warn-text",
  prog: "text-sec",
};

/** "76% of 3.7G"; the total goes when the table is narrow. */
function Used({
  percent,
  of,
  warn = false,
}: {
  percent?: number;
  of?: string;
  warn?: boolean;
}) {
  if (percent === undefined) return <span className="text-faint">·</span>;
  return (
    <>
      <span className={warn ? "text-warn" : ""}>{pct(percent)}</span>
      <span className="text-mut @max-[760px]:hidden"> of {of}</span>
    </>
  );
}
