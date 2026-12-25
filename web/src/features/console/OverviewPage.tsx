import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { useServers } from "../../data/queries";
import type { Server } from "../../data/types";
import { pct, plural, since, size } from "../../ui/format";
import {
  Fact,
  Facts,
  Glyph,
  Page,
  PageBar,
  Panel,
  SectionHead,
  StateText,
} from "../../ui/kit";
import {
  serverState,
  type Tone,
  toneText,
  versionBehind,
} from "../../ui/status";
import { type Alert, useOpenAlerts } from "../alerts/data";
import { AlertLink, alertText } from "../alerts/source";
import { useBackupSettings } from "../backups/settings";
import { cloudflareQuery } from "../cloudflare/data";
import { githubQuery } from "../github/data";
import { useConsoleOrgs } from "../orgs/data";
import { useRegistry } from "../registry/data";
import { useControlPlaneVersion, Version } from "../servers/parts";
import { shortAddress } from "../storage/address";
import { useStorage } from "../storage/data";
import { useUpdateNote } from "../update/data";

const DISK_WARN = 85;

const more =
  "text-xs text-mut hover:text-fg hover:underline underline-offset-3";

export function ConsoleOverview() {
  const servers = useServers();
  const alerts = useOpenAlerts("platform");
  return (
    <>
      <PageBar title="Overview" />
      <Page>
        <Health alerts={alerts} />
        <Numbers servers={servers} />
        <section aria-labelledby="servers">
          <SectionHead
            id="servers"
            right={
              <Link to="/console/servers" className={more}>
                All servers →
              </Link>
            }
          >
            Servers
          </SectionHead>
          <ServerTable servers={servers} />
        </section>
        <div className="@container">
          <div className="grid gap-x-8 gap-y-7 *:min-w-0 @min-[800px]:grid-cols-2">
            <Connections alerts={alerts} />
            <TopOrgs />
          </div>
        </div>
      </Page>
    </>
  );
}

type Item = { key: string; tone: Tone; text: ReactNode; to: ReactNode };

function Health({ alerts }: { alerts: Alert[] }) {
  const servers = useServers();
  const version = useControlPlaneVersion();
  const backups = useBackupSettings();
  const update = useUpdateNote();
  const items: Item[] = [];
  const serverLink = (s: Server, label: string) => (
    <Link to="/console/servers/$server" params={{ server: s.name }}>
      {label}
    </Link>
  );
  if (update?.available && !update.running) {
    items.push({
      key: "update",
      tone: "warn",
      text: (
        <>
          dock{" "}
          <span className="font-mono whitespace-nowrap">{update.latest}</span>{" "}
          is out; this Dock runs{" "}
          <span className="font-mono whitespace-nowrap">{update.version}</span>
        </>
      ),
      to: <Link to="/console/updates">Updates</Link>,
    });
  }
  const alerted = new Set(alerts.map((a) => a.server));
  for (const s of servers) {
    if (
      (s.status === "offline" || s.status === "incompatible") &&
      !alerted.has(s.name)
    ) {
      items.push({
        key: `server-${s.id}`,
        tone: s.status === "offline" ? "fail" : "warn",
        text: `${s.name} is ${serverState(s.status).label}`,
        to: serverLink(s, "Server"),
      });
    } else if (s.version && versionBehind(s.version, version)) {
      items.push({
        key: `server-${s.id}`,
        tone: "warn",
        text: (
          <>
            {s.name} runs dock{" "}
            <span className="whitespace-nowrap">{s.version}</span>, behind{" "}
            <span className="whitespace-nowrap">{version}</span>
          </>
        ),
        to: serverLink(s, "Server"),
      });
    }
  }
  if (!backups.off_box) {
    items.push({
      key: "backup-local",
      tone: "warn",
      text: "Backups are only on the servers they come from",
      to: <Link to="/console/backups">Keep them in storage</Link>,
    });
  }
  items.sort((a, b) => Number(b.tone === "fail") - Number(a.tone === "fail"));
  if (alerts.length === 0 && items.length === 0) {
    return (
      <p className="text-ok">
        <Glyph char="●" /> The platform is healthy: no open alerts, nothing
        needs attention.
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-1">
      {alerts.map((a) => (
        <AlertStrip key={a.id} alert={a} />
      ))}
      {items.length > 0 && (
        <ul aria-label="Needs attention" className="flex flex-col">
          {items.map((item) => (
            <li
              key={item.key}
              className="grid grid-cols-[14px_minmax(0,1fr)_auto] items-baseline gap-x-3 border-b border-soft py-2 last:border-0"
            >
              <span className={toneText[item.tone]}>
                <Glyph char={item.tone === "fail" ? "✕" : "▲"} />
              </span>
              <span>{item.text}</span>
              <span className="text-xs text-mut max-sm:col-start-2 [&_a:hover]:text-fg [&_a:hover]:underline [&_a]:underline-offset-3">
                {item.to} <span aria-hidden>→</span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function AlertStrip({ alert: a }: { alert: Alert }) {
  const critical = a.severity === "critical";
  const { text } = alertText(a);
  return (
    <div
      className={`flex flex-wrap items-baseline gap-x-3 gap-y-1 rounded-r-ctl border-l-2 px-3 py-2 ${critical ? "border-fail bg-fail-bg" : "border-warn bg-warn-bg"}`}
    >
      <span className={critical ? "text-fail" : "text-warn"}>{a.severity}</span>
      <span className="min-w-0 flex-1">
        {a.title}
        {text && <span className="block text-xs text-sec">{text}</span>}
      </span>
      <span className="text-xs text-mut">{since(a.opened_at)}</span>
      <AlertLink alert={a} className="btn sm no-underline" />
    </div>
  );
}

function Numbers({ servers }: { servers: Server[] }) {
  const orgs = useConsoleOrgs();
  const update = useUpdateNote();
  const [release, ...build] = update?.version.split("-") ?? [];
  const online = servers.filter((s) => s.status === "online").length;
  const t = servers.reduce(
    (t, s) => {
      const u = s.usage;
      if (!u) return t;
      return {
        cpus: t.cpus + u.cpus,
        busy: t.busy + (u.cpus * u.cpu_percent) / 100,
        memUsed: t.memUsed + u.memory_used_bytes,
        memTotal: t.memTotal + u.memory_total_bytes,
        diskUsed: t.diskUsed + u.disk_used_bytes,
        diskTotal: t.diskTotal + u.disk_total_bytes,
      };
    },
    { cpus: 0, busy: 0, memUsed: 0, memTotal: 0, diskUsed: 0, diskTotal: 0 },
  );
  const services = orgs.reduce((n, o) => n + o.services, 0);
  const none = <span className="font-normal text-faint">·</span>;
  return (
    <Facts>
      <Fact
        label="Servers"
        note={plural(servers.filter((s) => s.builder).length, "builder")}
      >
        {online}
        <span className="text-xs font-normal text-mut">
          {" "}
          / {servers.length} online
        </span>
      </Fact>
      <Fact
        label="CPU"
        note={t.cpus ? `of ${plural(t.cpus, "CPU")}` : "no sample yet"}
      >
        {t.cpus ? t.busy.toFixed(1) : none}
      </Fact>
      <Fact
        label="Memory"
        note={t.memTotal ? `of ${size(t.memTotal)}` : "no sample yet"}
      >
        {t.memTotal ? size(t.memUsed) : none}
      </Fact>
      <Fact
        label="Disk"
        note={t.diskTotal ? `of ${size(t.diskTotal)}` : "no sample yet"}
      >
        {t.diskTotal ? size(t.diskUsed) : none}
      </Fact>
      <Fact label="Organizations" note={plural(services, "service")}>
        <Link to="/console/orgs" className="text-inherit">
          {orgs.length}
        </Link>
      </Fact>
      <Fact
        label="Version"
        note={
          update?.running ? (
            <span className="text-prog">updating</span>
          ) : update?.available ? (
            <span className="text-warn">update available</span>
          ) : update?.latest ? (
            "up to date"
          ) : undefined
        }
      >
        <Link to="/console/updates" className="font-mono text-inherit">
          {release ?? "·"}
          {build.length > 0 && (
            <span className="block text-xs font-normal">{build.join("-")}</span>
          )}
        </Link>
      </Fact>
    </Facts>
  );
}

type Conn = {
  key: string;
  tone: Tone;
  name: ReactNode;
  detail: ReactNode;
  to: ReactNode;
};

function Connections({ alerts }: { alerts: Alert[] }) {
  const cloudflare = useQuery(cloudflareQuery()).data ?? [];
  const github = useQuery(githubQuery()).data;
  const storage = useStorage();
  const registry = useRegistry();
  const backups = useBackupSettings();
  const failing = new Map(
    alerts
      .filter((a) => a.kind === "connection_failed" && a.target?.connection)
      .map((a) => [a.target?.connection ?? "", a]),
  );
  const alertFor = (match: (conn: string) => boolean) =>
    [...failing.entries()].find(([conn]) => match(conn))?.[1];
  const rows: Conn[] = [];
  for (const cf of cloudflare) {
    const alert = failing.get(`cloudflare:${cf.name}`);
    rows.push({
      key: `cf-${cf.name}`,
      tone: cf.status !== "ok" || alert ? "warn" : "ok",
      name: `Cloudflare ${cf.name}`,
      detail:
        cf.status_reason ||
        alert?.message ||
        `${plural(cf.zones?.length ?? 0, "zone")}, used by ${(cf.used_by ?? []).join(" and ") || "nothing"}`,
      to: <Link to="/console/dns">DNS</Link>,
    });
  }
  for (const { app, installations } of github?.apps ?? []) {
    const alert = failing.get(`github:${app.slug}`);
    rows.push({
      key: `github-${app.slug}`,
      tone: alert ? "warn" : "ok",
      name: app.org ? `GitHub App of ${app.org}` : "GitHub App",
      detail:
        alert?.message ??
        `${app.slug} on ${app.owner}, ${plural(installations?.length ?? 0, "installation")}`,
      to: <Link to="/console/github">GitHub</Link>,
    });
  }
  for (const s of storage) {
    const alert = alertFor(
      (conn) => conn.startsWith("storage:") && conn.includes(s.bucket),
    );
    rows.push({
      key: `storage-${s.name}`,
      tone: alert ? "warn" : "ok",
      name: `Storage ${s.name}`,
      detail:
        alert?.message ??
        `${shortAddress(s)}, used by ${(s.used_by ?? []).join(" and ") || "nothing"}`,
      to: <Link to="/console/storage">Storage</Link>,
    });
  }
  if (registry.enabled) {
    const alert = alertFor((conn) => conn.startsWith("registry:"));
    rows.push({
      key: "registry",
      tone: alert || registry.last_prune_error ? "warn" : "ok",
      name: "Registry",
      detail:
        alert?.message ??
        registry.last_prune_error ??
        (registry.stored_bytes ? size(registry.stored_bytes) : "on"),
      to: <Link to="/console/registry">Registry</Link>,
    });
  }
  const latest = backups.control_plane.latest;
  rows.push({
    key: "cp-backup",
    tone: latest?.status === "failed" ? "fail" : latest ? "ok" : "warn",
    name: "Control plane backup",
    detail: latest
      ? `${latest.status === "failed" ? "failed" : latest.size_bytes ? size(latest.size_bytes) : latest.status} ${since(latest.started_at)} ago${latest.off_box ? "" : ", local only"}`
      : "none yet",
    to: <Link to="/console/backups">Backups</Link>,
  });
  return (
    <section aria-labelledby="connections" className="@container">
      <SectionHead id="connections">Connections</SectionHead>
      <ul className="border-t border-line">
        {rows.map((r) => (
          <li
            key={r.key}
            className="grid grid-cols-[14px_minmax(0,1fr)_auto] items-baseline gap-x-3 border-b border-soft py-2 @min-[420px]:grid-cols-[14px_190px_minmax(0,1fr)_auto]"
          >
            <span className={toneText[r.tone]}>
              <Glyph
                char={r.tone === "ok" ? "●" : r.tone === "fail" ? "✕" : "▲"}
              />
            </span>
            <span className="font-semibold">{r.name}</span>
            <span
              className={`min-w-0 break-words text-xs order-1 col-start-2 @min-[420px]:order-none @min-[420px]:col-auto ${r.tone === "ok" ? "text-mut" : "text-sec"}`}
            >
              {r.detail}
            </span>
            <span className="text-xs text-mut [&_a:hover]:text-fg [&_a:hover]:underline [&_a]:underline-offset-3">
              {r.to} <span aria-hidden>→</span>
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}

function TopOrgs() {
  const orgs = useConsoleOrgs().slice(0, 5);
  return (
    <section aria-labelledby="top-orgs">
      <SectionHead
        id="top-orgs"
        right={
          <Link to="/console/orgs" className={more}>
            Organizations →
          </Link>
        }
      >
        Top organizations by use
      </SectionHead>
      <Panel className="@container">
        <table>
          <thead>
            <tr>
              <th className="w-full">Organization</th>
              <th className="text-right">CPU</th>
              <th className="text-right">Memory</th>
              <th className="text-right @max-[440px]:hidden">Volumes</th>
              <th className="text-right">Bandwidth 30d</th>
            </tr>
          </thead>
          <tbody>
            {orgs.map((o) => (
              <tr key={o.slug} className="row-link">
                <td className="py-2 wrap-anywhere whitespace-normal">
                  <Link
                    to="/console/orgs"
                    search={{ org: o.slug }}
                    className="row-main"
                  >
                    {o.slug}
                  </Link>{" "}
                  {o.status !== "active" && (
                    <StateText
                      state={
                        o.status === "suspended"
                          ? { tone: "mut", label: "suspended" }
                          : { tone: "warn", label: "no admin" }
                      }
                    />
                  )}
                </td>
                <td className="py-2 text-right tabular-nums">
                  {(o.usage.cpu_percent / 100).toFixed(2)}
                </td>
                <td className="py-2 text-right tabular-nums">
                  {size(o.usage.memory_bytes)}
                </td>
                <td className="py-2 text-right tabular-nums @max-[440px]:hidden">
                  {o.usage.volume_read_at ? size(o.usage.volume_bytes) : "·"}
                </td>
                <td className="py-2 text-right tabular-nums">
                  {size(o.usage.bandwidth_bytes)}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Panel>
    </section>
  );
}

function Meter({ percent, warn = 101 }: { percent: number; warn?: number }) {
  const high = percent >= warn;
  return (
    <span
      className={`inline-flex items-center gap-2 ${high ? "text-warn" : ""}`}
    >
      <span className="h-1 w-14 overflow-hidden @max-[1130px]:hidden rounded-full bg-chip">
        <span
          className={`block h-full rounded-full ${high ? "bg-warn" : "bg-sec"}`}
          style={{ width: `${Math.min(100, percent)}%` }}
        />
      </span>
      {pct(percent)}
    </span>
  );
}

const dash = <span className="text-faint">·</span>;

function ServerTable({ servers }: { servers: Server[] }) {
  return (
    <Panel className="@container">
      <table>
        <thead>
          <tr>
            <th>Server</th>
            <th>Status</th>
            <th className="@max-[660px]:hidden">Runs</th>
            <th className="@max-[660px]:hidden">CPU</th>
            <th className="@max-[660px]:hidden">Memory</th>
            <th className="@max-[660px]:hidden">Disk</th>
            <th className="@max-[940px]:hidden">Version</th>
            <th aria-hidden />
          </tr>
        </thead>
        <tbody>
          {servers.map((s) => {
            const u = s.usage;
            const runs = [
              s.local && "control plane",
              s.builder && "builds",
              s.environments > 0 && plural(s.environments, "environment"),
            ]
              .filter(Boolean)
              .join(", ");
            const load = u && [
              `CPU ${pct(u.cpu_percent)}`,
              u.memory_total_bytes > 0 &&
                `memory ${pct((100 * u.memory_used_bytes) / u.memory_total_bytes)}`,
              u.disk_total_bytes > 0 &&
                `disk ${pct((100 * u.disk_used_bytes) / u.disk_total_bytes)}`,
            ];
            return (
              <tr key={s.id} className="row-link">
                <td className="py-2 font-mono @max-[660px]:w-full @max-[660px]:whitespace-normal">
                  <Link
                    to="/console/servers/$server"
                    params={{ server: s.name }}
                    className="row-main"
                  >
                    {s.name}
                  </Link>
                  <span className="block font-sans text-2xs text-mut @min-[660px]:hidden">
                    {load ? load.filter(Boolean).join(" · ") : runs}
                  </span>
                </td>
                <td className="py-2">
                  <StateText state={serverState(s.status)} />
                </td>
                <td className="w-full py-2 whitespace-normal text-mut @max-[660px]:hidden">
                  {runs || dash}
                </td>
                <td className="py-2 @max-[660px]:hidden">
                  {u ? <Meter percent={u.cpu_percent} /> : dash}
                </td>
                <td className="py-2 @max-[660px]:hidden">
                  {u?.memory_total_bytes ? (
                    <Meter
                      percent={
                        (100 * u.memory_used_bytes) / u.memory_total_bytes
                      }
                    />
                  ) : (
                    dash
                  )}
                </td>
                <td className="py-2 @max-[660px]:hidden">
                  {u?.disk_total_bytes ? (
                    <Meter
                      percent={(100 * u.disk_used_bytes) / u.disk_total_bytes}
                      warn={DISK_WARN}
                    />
                  ) : (
                    dash
                  )}
                </td>
                <td className="py-2 @max-[940px]:hidden">
                  <Version server={s} />
                </td>
                <td className="row-go" aria-hidden>
                  ›
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </Panel>
  );
}
