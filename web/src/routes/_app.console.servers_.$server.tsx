import { useQuery, useSuspenseQuery } from "@tanstack/react-query";
import {
  createFileRoute,
  Link,
  Navigate,
  notFound,
  useLocation,
} from "@tanstack/react-router";
import { lazy, Suspense, useMemo, useState } from "react";
import { ApiError } from "../api/client";
import { queries, useIsOperator, useServer, useServers } from "../data/queries";
import type {
  Server,
  ServerDetail,
  ServerService,
  ServerUsage,
  StatsRange,
} from "../data/types";
import { BuilderLine } from "../features/builders/BuilderLine";
import { previews } from "../features/org/RunsOn";
import { DiskBreakdown, DiskSummary } from "../features/servers/DiskBreakdown";
import { DrainSection } from "../features/servers/DrainSection";
import { drainQuery } from "../features/servers/drain";
import { Fold } from "../features/servers/Fold";
import {
  containersQuery,
  groupOf,
  type ServerContainers,
} from "../features/servers/inventory";
import { LinkSection } from "../features/servers/LinkSection";
import { MemoryBreakdown } from "../features/servers/MemoryBreakdown";
import { NoneYet } from "../features/servers/RunsHere";
import { environmentLabel, runsOnServer } from "../features/servers/runs";
import {
  ServerActions,
  type ServerAsk,
} from "../features/servers/ServerActions";
import { ServerOrgs, serverOrgsSummary } from "../features/servers/ServerOrgs";
import { ShellSwitch } from "../features/servers/switches";
import { TunnelSection } from "../features/servers/TunnelSection";
import { LineChart } from "../features/stats/LineChart";
import { useLiveServer } from "../features/stats/live";
import { LiveNote, RangeSwitch, Stat } from "../features/stats/parts";
import {
  type Point,
  rangeMs,
  ranges,
  serverRange,
  validateRange,
} from "../features/stats/series";
import { CliHint } from "../ui/CliHint";
import { ago, pct, plural, size } from "../ui/format";
import {
  Act,
  Glyph,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Page,
  PageBar,
  Panel,
  StateText,
} from "../ui/kit";
import { containerState, serverState } from "../ui/status";

const RenameServer = lazy(() => import("../features/servers/RenameServer"));
const Containers = lazy(() => import("../features/servers/Containers"));

// One server: live usage and history, then a row per section (environments,
// services, memory, disk, network, shell, drain) that opens in place
// (ADR 0099).
// /console/servers/homelab?range=24h
export const Route = createFileRoute("/_app/console/servers_/$server")({
  validateSearch: validateRange,
  loaderDeps: ({ search }) => ({
    range: search.range ?? serverRange.get(),
  }),
  loader: async ({ context: { queryClient }, params, deps }) => {
    try {
      await Promise.all([
        queryClient.ensureQueryData(queries.server(params.server)),
        queryClient.ensureQueryData(
          queries.serverStats(params.server, deps.range),
        ),
        queryClient.ensureQueryData(drainQuery(params.server)),
      ]);
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) throw notFound();
      throw error;
    }
  },
  component: ServerPage,
  notFoundComponent: ServerNotFound,
});

function ServerNotFound() {
  const { server } = Route.useParams();
  return (
    <>
      <PageBar
        parent={
          <Link to="/console/servers" className="hover:text-fg">
            Servers
          </Link>
        }
        title="Not found"
      />
      <Page gap="gap-2">
        <p data-not-found className="text-md">
          There's no server called <b className="font-mono">{server}</b>.
        </p>
        <p className="text-mut">It may have been removed or renamed.</p>
        <Link to="/console/servers" className="btn pri mt-2 self-start">
          Back to servers
        </Link>
      </Page>
    </>
  );
}

/**
 * One server (ADR 0099): its state and what it runs in a sentence, live
 * usage with the range's lines, then one row per section that says its
 * state and opens in place (the address's #section opens one too). Drain
 * is a button in the bar, since moving everything off a server is the big
 * thing done here; Rename, the link key and Remove are in "···". Shell
 * opens a root shell on its own page, for operators; while it is off it
 * opens the Shell section, which turns it on.
 */
function ServerPage() {
  const { server: name } = Route.useParams();
  const range = Route.useSearch().range ?? serverRange.get();
  const navigate = Route.useNavigate();
  const detail = useServer(name);
  const { server } = detail;
  const live = useLiveServer(name);
  const operator = useIsOperator();
  const [renaming, setRenaming] = useState(false);
  const [ask, setAsk] = useState<ServerAsk>();
  const hash = useLocation({ select: (l) => l.hash });
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set([hash]));
  const [seen, setSeen] = useState(hash);
  if (hash !== seen) {
    setSeen(hash);
    setOpen((was) => new Set(was).add(hash));
  }
  const toggle = (id: string) =>
    setOpen((was) => {
      const next = new Set(was);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  const listed = useServers().find((s) => s.id === server.id)?.name;
  const renamed = server.id > 0 && listed && listed !== name ? listed : null;
  const facts = [
    server.version && `dock ${server.version}`,
    server.local && "control plane",
  ]
    .filter(Boolean)
    .join(" · ");
  const canDrain = server.status !== "joining";
  const joining = server.status === "joining";
  const hasKey = !server.local && !joining && server.status !== "revoked";
  const show = (id: string) => {
    setOpen((was) => new Set(was).add(id));
    requestAnimationFrame(() =>
      document.getElementById(id)?.scrollIntoView({ block: "start" }),
    );
  };

  return (
    <>
      {renamed && (
        <Navigate
          from={Route.fullPath}
          params={{ server: renamed }}
          search
          replace
        />
      )}
      <PageBar
        parent={
          <Link to="/console/servers" className="hover:text-fg">
            Servers
          </Link>
        }
        title={<span className="font-mono">{name}</span>}
        after={<StateText state={serverState(server.status)} />}
        actions={
          <>
            {operator && !joining && (
              <ShellButton server={server} onSetUp={() => show("shell")} />
            )}
            {canDrain && (
              <Act
                cli={`dock server drain ${name}`}
                onClick={() => show("drain")}
              >
                {server.drain ? "Draining" : "Drain"}
              </Act>
            )}
            {(server.id > 0 || joining) && (
              <MoreMenu>
                {(close) => (
                  <>
                    {server.id > 0 && (
                      <MoreItem
                        close={close}
                        cli={`dock server rename ${name} <name>`}
                        onClick={() => setRenaming(true)}
                      >
                        Rename…
                      </MoreItem>
                    )}
                    {hasKey && server.status === "online" && (
                      <MoreItem
                        close={close}
                        cli={`dock server rotate-key ${name}`}
                        onClick={() => setAsk("rotate")}
                      >
                        New link key…
                      </MoreItem>
                    )}
                    {!server.local && server.id > 0 && <MoreSeparator />}
                    {hasKey && (
                      <MoreItem
                        close={close}
                        danger
                        cli={`dock server revoke ${name}`}
                        onClick={() => setAsk("revoke")}
                      >
                        Revoke key…
                      </MoreItem>
                    )}
                    {!server.local && (
                      <MoreItem
                        close={close}
                        danger
                        disabled={joining && server.environments > 0}
                        cli={
                          joining && server.environments > 0
                            ? `${plural(server.environments, "environment")} still belong here: drain it once it's online`
                            : `dock server remove ${name}`
                        }
                        onClick={() => setAsk("remove")}
                      >
                        {joining ? "Cancel join…" : "Remove server…"}
                      </MoreItem>
                    )}
                  </>
                )}
              </MoreMenu>
            )}
          </>
        }
      />
      {renaming && (
        <Suspense fallback={null}>
          <RenameServer server={server} onClose={() => setRenaming(false)} />
        </Suspense>
      )}
      {ask && (
        <ServerActions
          server={server}
          ask={ask}
          onDrain={() => show("drain")}
          onClose={() => setAsk(undefined)}
        />
      )}
      <Page>
        <div className="flex flex-col gap-1">
          <StatusSentence detail={detail} />
          {facts && <p className="text-mut">{facts}</p>}
          {!joining && (
            <p>
              <BuilderLine server={server} />
            </p>
          )}
        </div>

        {!joining && (
          <section aria-label="Usage" className="flex flex-col gap-2">
            <div className="flex flex-wrap items-start gap-x-6 gap-y-2">
              <Now usage={server.usage} server={server} />
              <span className="ml-auto">
                <RangeSwitch
                  value={range}
                  options={ranges}
                  onChange={(r) => {
                    serverRange.set(r);
                    navigate({
                      search: { range: r },
                      replace: true,
                    });
                  }}
                />
              </span>
            </div>
            <History
              name={name}
              range={range}
              usage={server.usage}
              server={server}
            />
            {server.status === "online" && <LiveNote state={live} />}
          </section>
        )}

        <div>
          <Fold
            id="environments"
            label="Environments"
            summary={environmentsSummary(server)}
            open={open.has("environments")}
            onToggle={() => toggle("environments")}
          >
            <ServerEnvironments server={server} />
          </Fold>
          {server.id > 0 && (
            <Fold
              id="organizations"
              label="Organizations"
              summary={serverOrgsSummary(server)}
              open={open.has("organizations")}
              onToggle={() => toggle("organizations")}
            >
              <ServerOrgs key={server.id} server={server} />
            </Fold>
          )}
          <ContainersFold
            detail={detail}
            open={open.has("containers")}
            onToggle={() => toggle("containers")}
          />
          <Fold
            id="memory"
            label="Memory"
            summary={memorySummary(server)}
            open={open.has("memory")}
            onToggle={() => toggle("memory")}
          >
            {server.usage?.memory_parts?.length ? (
              <MemoryBreakdown usage={server.usage} />
            ) : (
              <p className="text-mut">
                No breakdown from this server yet: it needs cgroup v2 and a dock
                that reports one.
              </p>
            )}
            {server.running_services > 0 && (
              <p>
                The limits of its{" "}
                {plural(server.running_services, "running service")} add up to{" "}
                {size(server.running_limit_bytes)}. Nothing is set aside for
                them.
              </p>
            )}
          </Fold>
          {server.status === "online" && (
            <Fold
              id="disk"
              label="Disk"
              summary={<DiskSummary server={name} />}
              open={open.has("disk")}
              onToggle={() => toggle("disk")}
            >
              <DiskBreakdown server={name} />
            </Fold>
          )}
          <Fold
            id="network"
            label="Network"
            summary={networkSummary(server)}
            open={open.has("network")}
            onToggle={() => toggle("network")}
          >
            <LinkSection server={server} />
            {(server.tunnel || server.tunnel_port > 0) && (
              <TunnelSection server={server} />
            )}
          </Fold>
          <Fold
            id="shell"
            label="Shell"
            summary={
              server.shell
                ? "on for operators: root shell and containers Dock doesn't manage"
                : "off: no root shell or container actions from Dock"
            }
            open={open.has("shell")}
            onToggle={() => toggle("shell")}
          >
            <ShellSwitch server={server} />
            {server.shell && (
              <p className="text-mut">
                Turning it off ends every open shell on {name}.
              </p>
            )}
          </Fold>
          {canDrain && (
            <Fold
              id="drain"
              label="Drain"
              summary={
                server.drain
                  ? "draining now"
                  : "move everything off this server without downtime"
              }
              open={open.has("drain")}
              onToggle={() => toggle("drain")}
            >
              <DrainSection detail={detail} />
            </Fold>
          )}
        </div>
      </Page>
    </>
  );
}

/**
 * The bar's Shell: a link to the server's terminal page, so it opens in a
 * second tab too; a button to the section that turns it on while it is
 * off; or disabled, saying why, while the server can't be reached.
 */
function ShellButton({
  server,
  onSetUp,
}: {
  server: Server;
  onSetUp: () => void;
}) {
  const cli = `dock server shell ${server.name}`;
  if (!server.shell)
    return (
      <Act cli={cli} onClick={onSetUp}>
        Shell
      </Act>
    );
  const why =
    server.status !== "online"
      ? `${server.name} is ${server.status}.`
      : undefined;
  if (why)
    return (
      <Act cli={cli} disabled reason={why}>
        Shell
      </Act>
    );
  return (
    <CliHint cli={cli} className="act">
      <Link
        className="btn"
        to="/console/servers/$server/shell"
        params={{ server: server.name }}
      >
        Shell
      </Link>
    </CliHint>
  );
}

const environmentsSummary = (server: Server) =>
  runsOnServer(server)
    .map(({ org, names }) => `${org} ${names}`)
    .join(" · ") ||
  (server.org_environments?.length ? "nothing new goes here" : "none yet");

function servicesSummary(services: ServerService[]) {
  if (services.length === 0) return "no services";
  const counts = new Map<string, number>();
  for (const s of services) {
    const label = containerState(s).label;
    counts.set(label, (counts.get(label) ?? 0) + 1);
  }
  return `${plural(services.length, "service")}: ${[...counts].map(([l, n]) => `${n} ${l}`).join(", ")}`;
}

function memorySummary(s: Server) {
  const u = s.usage;
  const total = u?.memory_total_bytes || s.memory_bytes;
  return u && total
    ? `${size(u.memory_used_bytes)} of ${size(total)} used`
    : "no sample yet";
}

function networkSummary(s: Server) {
  const ingress =
    s.status === "joining"
      ? "reported when it connects"
      : s.ingress === "cloudflare_tunnel"
        ? "Cloudflare tunnel"
        : `direct${s.public_ips?.length ? `, DNS at ${s.public_ips.join(", ")}` : ""}`;
  return [
    ingress,
    s.base_domain && `hostnames under ${s.base_domain}`,
    s.tunnel
      ? "tunnel set up"
      : s.ingress !== "cloudflare_tunnel" && "no tunnel",
  ]
    .filter(Boolean)
    .join(" · ");
}

function StatusSentence({ detail }: { detail: ServerDetail }) {
  const { server: s } = detail;
  const what = s.environments
    ? `${plural(s.environments, "environment")} of ${plural(s.projects, "project")}`
    : "nothing yet";
  switch (s.status) {
    case "offline":
      return (
        <p className="text-md leading-normal">
          <span className="text-fail">✕</span> Offline
          {s.last_seen_at && `, last seen ${ago(s.last_seen_at)}`}.{" "}
          <span className="text-mut">
            {s.environments
              ? `Its ${what} keep running there but can't be deployed until it is back.`
              : "Nothing is placed here; it is safe to remove."}
          </span>
        </p>
      );
    case "joining":
      return (
        <p className="text-md leading-normal">
          <span className="text-prog">
            <Glyph char="◐" />
          </span>{" "}
          Joining.{" "}
          <span className="text-mut">
            Waiting for <span className="font-mono">dock node join</span> to
            connect with the token shown when it was added. Lost the token?
            Remove it and add it again.
          </span>
        </p>
      );
    case "incompatible":
      return (
        <p className="text-md leading-normal">
          <span className="text-warn">▲</span> Connected, but dock{" "}
          {s.version || "there"} is too far from this control plane's.{" "}
          <span className="text-mut">
            Nothing is placed or deployed here until dock is upgraded on it.
          </span>
        </p>
      );
    case "revoked":
      return (
        <p className="text-md leading-normal">
          <span className="text-mut">○</span> Revoked
          {s.revoked_at && ` ${ago(s.revoked_at)}`}.{" "}
          <span className="text-mut">
            {s.environments
              ? `Its ${what} keep running there but can't be reached or deployed. Add it again under this name to re-join.`
              : "Nothing is placed here; it is safe to remove."}
          </span>
        </p>
      );
    case "online":
      break;
  }
  return (
    <p className="text-md leading-normal">
      <span className="text-ok">●</span> Online, running {what}.
      {!s.all_orgs && !s.orgs?.length && (
        <span className="text-mut"> Closed to every organization.</span>
      )}
    </p>
  );
}

function Now({ usage, server }: { usage?: ServerUsage; server: Server }) {
  if (!usage) {
    return (
      <p className="text-mut">
        {server.status === "online"
          ? "No sample yet. One is taken every minute."
          : `No sample while it is ${server.status}.`}
      </p>
    );
  }
  const dataDir = usage.disks?.[1];
  return (
    <div className="flex flex-wrap gap-x-10 gap-y-3">
      <Stat
        label="CPU"
        value={pct(usage.cpu_percent)}
        of={`of ${usage.cpus} CPUs`}
      />
      <Stat
        label="Memory"
        value={size(usage.memory_used_bytes)}
        of={`/ ${size(usage.memory_total_bytes || server.memory_bytes)}`}
      />
      <Stat
        label="Disk"
        value={size(usage.disk_used_bytes)}
        of={
          usage.disk_total_bytes
            ? `/ ${size(usage.disk_total_bytes)}`
            : undefined
        }
      />
      {dataDir && (
        <Stat
          label="Data dir disk"
          value={size(dataDir.used_bytes)}
          of={`/ ${size(dataDir.total_bytes)}`}
        />
      )}
      <Stat label="Load" value={usage.load1.toFixed(2)} of="1 min avg" />
    </div>
  );
}

function History({
  name,
  range,
  usage,
  server,
}: {
  name: string;
  range: StatsRange;
  usage?: ServerUsage;
  server: Server;
}) {
  const { data: stats, dataUpdatedAt } = useSuspenseQuery(
    queries.serverStats(name, range),
  );
  const series = useMemo(() => {
    const of = (pick: (p: (typeof stats.points)[number]) => number): Point[] =>
      stats.points.map((p) => ({ t: Date.parse(p.time), v: pick(p) }));
    return {
      cpu: of((p) => p.cpu_percent),
      memory: of((p) => p.memory_used_bytes),
      disk: of((p) => p.disk_used_bytes),
    };
  }, [stats]);
  const to = dataUpdatedAt;
  const from = to - rangeMs[range];
  const memoryTotal = usage?.memory_total_bytes || server.memory_bytes;
  const diskTotal = usage?.disk_total_bytes;
  const common = { from, to, resolution: stats.resolution_seconds };
  return (
    <div className="mt-2 grid gap-x-8 gap-y-5 lg:grid-cols-3">
      <LineChart
        {...common}
        title="CPU"
        points={series.cpu}
        max={100}
        format={pct}
      />
      <LineChart
        {...common}
        title="Memory"
        points={series.memory}
        max={memoryTotal || peak(series.memory)}
        format={size}
      />
      <LineChart
        {...common}
        title="Disk"
        points={series.disk}
        max={diskTotal || peak(series.disk)}
        format={size}
      />
    </div>
  );
}

const peak = (points: Point[]) => Math.max(1, ...points.map((p) => p.v)) * 1.2;

/** What organizations run here, and what is still here of theirs. */
function ServerEnvironments({ server }: { server: Server }) {
  const environments = server.org_environments ?? [];
  if (environments.length === 0)
    return server.id === 0 ? null : <NoneYet server={server} />;
  return (
    <Panel>
      <table>
        <thead>
          <tr>
            <th>Organization</th>
            <th>Environment</th>
            <th>Now</th>
          </tr>
        </thead>
        <tbody>
          {environments.map((e) => (
            <tr key={`${e.org}/${e.name}`}>
              <td className="max-sm:whitespace-normal">{e.org_name}</td>
              <td
                className={`max-sm:whitespace-normal max-sm:wrap-anywhere ${e.name === previews ? "" : "font-mono"}`}
              >
                {environmentLabel(e.name)}
              </td>
              <td className="whitespace-normal max-sm:wrap-anywhere sm:w-full">
                {e.projects?.length ? (
                  <span className="font-mono">{e.projects.join(", ")}</span>
                ) : (
                  <span className="text-mut">none</span>
                )}
                {!e.listed && (
                  <span className="text-mut">
                    {" "}
                    · not on the list for new ones
                  </span>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </Panel>
  );
}

/**
 * The Containers section: every container on the server, read with the
 * page and kept live while open. Closed, it counts them; the table
 * loads when it opens.
 */
function ContainersFold({
  detail: { server, services },
  open,
  onToggle,
}: {
  detail: ServerDetail;
  open: boolean;
  onToggle: () => void;
}) {
  const online = server.status === "online";
  const { data, error } = useQuery({
    ...containersQuery(server.name),
    enabled: online,
  });
  return (
    <Fold
      id="containers"
      label="Containers"
      summary={containersSummary(services, data)}
      open={open}
      onToggle={onToggle}
    >
      <Suspense fallback={<p className="text-mut">Loading…</p>}>
        <Containers
          server={server}
          services={services}
          list={online ? data : undefined}
          error={error}
        />
      </Suspense>
    </Fold>
  );
}

function containersSummary(
  services: ServerService[],
  list: ServerContainers | undefined,
) {
  const counts = { services: 0, dock: 0, other: 0 };
  for (const c of list?.containers ?? []) counts[groupOf(c)]++;
  const parts = [servicesSummary(services)];
  if (counts.dock) parts.push(`${counts.dock} of Dock's own`);
  if (counts.other) parts.push(`${counts.other} not managed by Dock`);
  return parts.join(" · ");
}
