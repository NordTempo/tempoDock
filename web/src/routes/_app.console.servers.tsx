import { createFileRoute, Link } from "@tanstack/react-router";
import { memo, useState } from "react";
import { queries, useServers } from "../data/queries";
import type { Server } from "../data/types";
import { type Alert, usePlatformOpenAlerts } from "../features/alerts/data";
import { ConsoleTabs } from "../features/console/ConsoleTabs";
import { AddServer } from "../features/servers/AddServer";
import { statusTitle, Version } from "../features/servers/parts";
import { useShortcuts } from "../shell/keys";
import { pct, plural, since, size, until } from "../ui/format";
import { Act, Glyph, Page, PageBar, Panel, StateText } from "../ui/kit";
import { serverState } from "../ui/status";

// Every server: link status, version, ingress, what it accepts, how full
// it is. Add servers (A), switch accepted kinds and builds inline, and open
// a server for its link, statistics and placements. The list carries each
// server's latest sample; usage and server status events keep it current.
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
  const [adding, setAdding] = useState(false);
  const full = usePlatformOpenAlerts().filter(
    (a) => a.kind === "memory" && !a.cleared_at,
  );

  useShortcuts([{ key: "n", label: "add server", run: () => setAdding(true) }]);

  return (
    <>
      <PageBar
        title="Servers"
        actions={
          <Act primary cli="dock server add" onClick={() => setAdding(true)}>
            Add server <kbd>N</kbd>
          </Act>
        }
      />
      <Page>
        {adding && <AddServer onClose={() => setAdding(false)} />}
        <Warnings servers={servers} full={full} />
        <Panel>
          <table>
            <thead>
              <tr>
                <th>Server</th>
                <th>Status</th>
                <th className="max-sm:hidden">Takes</th>
                <th className="text-right max-sm:hidden">CPU</th>
                <th className="text-right max-sm:hidden">Memory</th>
                <th className="text-right max-md:hidden">Disk</th>
                <th className="max-lg:hidden">Version</th>
                <th aria-hidden />
              </tr>
            </thead>
            <tbody>
              {servers.map((s) => (
                <ServerRow
                  key={s.id}
                  server={s}
                  full={full.some((a) => a.server === s.name)}
                />
              ))}
            </tbody>
          </table>
        </Panel>
      </Page>
    </>
  );
}

/** What needs a look before the table: nothing while every server is fine. */
function Warnings({ servers, full }: { servers: Server[]; full: Alert[] }) {
  const live = servers.filter((s) => s.status !== "revoked");
  const lines = [
    ...full.map((a) => {
      const u = live.find((s) => s.name === a.server)?.usage;
      const left = u && size(u.memory_total_bytes - u.memory_used_bytes);
      return `${a.server} ${left ? `has ${left} of memory left` : "is nearly out of memory"}. Services may be killed. Move something off it, or add a server.`;
    }),
    live.length === 1 &&
      "One server runs the control plane and every app. Add a second to spread the load.",
  ].filter((l) => l !== false);
  if (!lines.length) return null;
  return (
    <div className="flex flex-col gap-1.5 text-warn-text">
      {lines.map((line) => (
        <p key={line}>
          <span className="text-warn">
            <Glyph char="▲" />
          </span>{" "}
          {line}
        </p>
      ))}
    </div>
  );
}

function takes(s: Server): string {
  const kinds = [
    s.accepts_production && "production",
    s.accepts_non_production && "non-production",
  ].filter(Boolean);
  return [
    kinds.join(" and ") || "no environments",
    s.disabled_for_placement && "no new projects",
    s.builder && "builds",
  ]
    .filter(Boolean)
    .join(", ");
}

function statusNote(s: Server) {
  switch (s.status) {
    case "offline":
      return s.last_seen_at
        ? `last seen ${since(s.last_seen_at)} ago`
        : "never connected";
    case "joining":
      if (!s.join_expires_at) return "waiting for it to connect";
      return Date.parse(s.join_expires_at) > Date.now()
        ? `token expires in ${until(s.join_expires_at)}`
        : "token expired, remove and add again";
    case "incompatible":
      return "upgrade dock there";
    case "revoked":
      return s.revoked_at ? `${since(s.revoked_at)} ago` : undefined;
    case "online":
      return undefined;
  }
}

const ServerRow = memo(function ServerRow({
  server: s,
  full,
}: {
  server: Server;
  full: boolean;
}) {
  const offline = s.status === "offline";
  const usage = s.usage;
  const memoryTotal = usage?.memory_total_bytes || s.memory_bytes;
  const memory =
    usage && memoryTotal
      ? pct((100 * usage.memory_used_bytes) / memoryTotal)
      : undefined;
  const disk = usage?.disk_total_bytes
    ? pct((100 * usage.disk_used_bytes) / usage.disk_total_bytes)
    : undefined;
  const dash = <span className="text-faint">·</span>;
  const note = statusNote(s);
  const holds = s.environments
    ? `${plural(s.environments, "environment")} of ${plural(s.projects, "project")}`
    : s.status === "joining"
      ? ""
      : `empty${offline && !s.local ? ", safe to remove" : ""}`;
  return (
    <tr id={s.name} className={`row-link ${offline ? "bg-fail-bg/50" : ""}`}>
      <td className="py-2.5 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
        <Link
          to="/console/servers/$server"
          params={{ server: s.name }}
          className="row-main font-mono font-medium"
        >
          {s.name}
        </Link>
        <span className="block text-xs text-mut">
          {[s.local && "control plane", holds].filter(Boolean).join(", ")}
        </span>
        {usage && (
          <span className="block text-xs text-mut sm:hidden">
            CPU {pct(usage.cpu_percent)}
            {memory && (
              <>
                {" · "}
                <span className={full ? "text-warn" : ""}>memory {memory}</span>
              </>
            )}
            {disk && ` · disk ${disk}`}
          </span>
        )}
      </td>
      <td className="py-2.5" title={statusTitle(s)}>
        <StateText state={serverState(s.status)} />
        {note && <div className="text-xs text-mut">{note}</div>}
      </td>
      <td className="w-full py-2.5 whitespace-normal text-sec max-sm:hidden">
        {takes(s)}
        {s.ingress === "cloudflare_tunnel" && s.status !== "joining" && (
          <span className="block text-xs text-mut">
            through a Cloudflare tunnel
          </span>
        )}
      </td>
      <td className="py-2.5 text-right tabular-nums max-sm:hidden">
        {usage ? pct(usage.cpu_percent) : dash}
        {usage && (
          <span className="block text-xs text-mut">
            of {plural(usage.cpus, "CPU")}
          </span>
        )}
      </td>
      <td className="py-2.5 text-right tabular-nums max-sm:hidden">
        {memory ? (
          <span className={full ? "text-warn" : ""}>{memory}</span>
        ) : (
          dash
        )}
        {memoryTotal > 0 && (
          <span className="block text-xs text-mut">
            {usage && size(usage.memory_used_bytes)} of {size(memoryTotal)}
          </span>
        )}
      </td>
      <td className="py-2.5 text-right tabular-nums max-md:hidden">
        {disk ?? dash}
        {usage && disk && (
          <span className="block text-xs text-mut">
            {size(usage.disk_used_bytes)} of {size(usage.disk_total_bytes)}
          </span>
        )}
      </td>
      <td className="py-2.5 max-lg:hidden">
        <Version server={s} />
      </td>
      <td className="row-go" aria-hidden>
        ›
      </td>
    </tr>
  );
});
