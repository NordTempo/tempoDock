import {
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useEffectEvent, useRef, useState } from "react";
import { currentOrg } from "../api/client";
import { useEventStream } from "../api/events";
import type { components } from "../api/schema";
import { alertKeys, applyAlertEvent } from "../features/alerts/data";
import { backupSettingsKey } from "../features/backups/settings";
import { applyRedirectEvent, cloudflareKey } from "../features/cloudflare/data";
import { applyEmailEvent } from "../features/console/email";
import { featuresKey } from "../features/console/features";
import { databasesKey } from "../features/databases/data";
import type { OrgDatabase } from "../features/databases/list";
import { applyScanEvent } from "../features/images/data";
import { applyJobEvent, applyJobRunEvent } from "../features/jobs/data";
import { applyMoveEvent } from "../features/move/data";
import {
  applyQueueEvent,
  applyQueueRelease,
  rereadQueue,
} from "../features/queue/data";
import { registryKey } from "../features/registry/data";
import { applyAccessRequestEvent } from "../features/requests/data";
import { applyRunEvent } from "../features/runs/data";
import { type HostChecks, hostChecksKey } from "../features/security/data";
import { diskKey } from "../features/servers/disk";
import { applyDrainEvent } from "../features/servers/drain";
import { storageKey } from "../features/storage/data";
import { applyUpdateEvent, updateKey } from "../features/update/data";
import { applyUptimeEvent } from "../features/uptime/data";
import { useOrg } from "../shell/location";
import { useMountEffect, useTimeout } from "../ui/hooks";
import { refetchedOnSettle, refetchSoon } from "./action";
import { recordLiveEvent } from "./feed";
import { lineBuffer } from "./lineBuffer";
import { setLiveStatus, useLiveAttempt } from "./liveStatus";
import { type Backlog, LOG_CAP, logsPath, serviceUrl } from "./logsPath";
import { signedOut } from "./mutations";
import { orgVisit } from "./orgVisit";
import { outgoingEnded, outgoingKey } from "./outgoing";
import { followProjectRename, reconcileProjectNames } from "./projectRename";
import { findService, forgetEnvironment, keys, queries } from "./queries";
import { patchLive, readAfterGap } from "./soon";
import type {
  Environment,
  LiveEvent,
  LogLine,
  ProjectOverview,
  Release,
  ReleaseSummary,
  Server,
  ServerDetail,
  ServerStats,
  ServiceRef,
  ServiceStats,
  ServiceTraffic,
  ServiceView,
  StatsRange,
  TrafficPoint,
} from "./types";

const busEvents = [
  "project_renamed",
  "release",
  "release_event",
  "service_status",
  "domain",
  "audit",
  "drift",
  "lagged",
  "usage",
  "traffic",
  "server",
  "alert",
  "update",
  "disk",
  "analytics",
  "environment_lock",
  "access_request",
  "run",
  "uptime",
  "job",
  "environment_move",
  "service_move",
  "server_drain",
  "cloudflare_redirect",
  "sleep",
  "scan",
  "email",
  "git",
  "deploy_queue",
  "server_link",
] as const satisfies readonly Exclude<LiveEvent["type"], "build_log">[];

const refOf = (e: LiveEvent): ServiceRef | null =>
  e.project && e.environment && e.service
    ? { project: e.project, environment: e.environment, service: e.service }
    : null;

/** Replaces one service in a cached overview. */
export function patchService(
  queryClient: QueryClient,
  ref: ServiceRef,
  patch: (s: ServiceView) => ServiceView,
) {
  queryClient.setQueryData<ProjectOverview>(keys.overview(ref.project), (o) =>
    o
      ? {
          ...o,
          environments: o.environments.map((env) =>
            env.environment.name === ref.environment
              ? {
                  ...env,
                  services: env.services.map((s) =>
                    s.service.name === ref.service ? patch(s) : s,
                  ),
                }
              : env,
          ),
        }
      : o,
  );
}

function upsertRelease(list: Release[] | undefined, release: Release) {
  if (!list) return list;
  const rest = list.filter((r) => r.number !== release.number);
  return [release, ...rest].sort((a, b) => b.number - a.number);
}

const summarize = ({
  number,
  status,
  source,
  image_ref,
  image_id,
  commit,
  created_by,
  created_at,
  error,
  error_code,
  diagnosis,
}: Release): ReleaseSummary => ({
  number,
  status,
  source,
  image_ref,
  image_id,
  commit,
  created_by,
  created_at,
  error,
  error_code,
  diagnosis,
});

const inFlight = (status: Release["status"]) =>
  status === "queued" ||
  status === "building" ||
  status === "starting" ||
  status === "health_checking";

function applyRelease(
  queryClient: QueryClient,
  ref: ServiceRef,
  release: Release,
  rollbackTo: number | undefined,
) {
  const overview = queryClient.getQueryData<ProjectOverview>(
    keys.overview(ref.project),
  );
  if (!overview) return;
  const cached = findService(overview, ref);
  if (!cached) {
    refetchSoon(queryClient, keys.overview(ref.project));
    return;
  }
  const summary = summarize(release);
  const { number, status } = release;
  // Whether this deploy clears the last failed one, only a read says.
  if (status === "active" && cached.last_failed_deploy)
    refetchSoon(queryClient, keys.overview(ref.project));
  const role = (r: ReleaseSummary | undefined, has: boolean) =>
    has ? summary : r?.number === number ? undefined : r;
  patchService(queryClient, ref, (s) => {
    const active = role(s.active_release, status === "active");
    return {
      ...s,
      service: { ...s.service, active_release: active?.number },
      active_release: active,
      deploying: role(s.deploying, inFlight(status)),
      latest_release:
        (s.latest_release?.number ?? 0) > number ? s.latest_release : summary,
      rollback_to: rollbackTo,
    };
  });
}

/** Rereads which variables have an old address, for a project that has any. */
function rereadAddresses(queryClient: QueryClient, project: string) {
  const queryKey = keys.overview(project);
  const overview = queryClient.getQueryData<ProjectOverview>(queryKey);
  if (
    overview?.environments.some((e) => e.services.some((s) => s.address_uses))
  )
    refetchSoon(queryClient, queryKey);
}

/**
 * Applies one event to the query cache. Frequent, small events (releases,
 * progress lines, status, domains) patch it in place; the rest invalidate
 * what they affect and let active queries refetch.
 */
export function applyLiveEvent(queryClient: QueryClient, event: LiveEvent) {
  const ref = refOf(event);
  switch (event.type) {
    case "release": {
      const release = event.release;
      if (!ref || !release) return;
      const list = keys.releases(ref);
      patchLive(queryClient, list, () =>
        queryClient.setQueriesData<Release[]>({ queryKey: list }, (old) =>
          upsertRelease(old, release),
        ),
      );
      const detail = keys.release(ref, release.number);
      patchLive(queryClient, detail, () =>
        queryClient.setQueryData<Release>(
          detail,
          (old) => old && { ...release, events: old.events, scan: old.scan },
        ),
      );
      patchLive(queryClient, keys.overview(ref.project), () =>
        applyRelease(queryClient, ref, release, event.rollback_to),
      );
      // A failed deploy puts the service's image back, which only a read says.
      if (release.status === "failed")
        refetchSoon(queryClient, keys.overview(ref.project));
      if (!inFlight(release.status)) rereadAddresses(queryClient, ref.project);
      applyQueueRelease(queryClient, ref, release);
      if (
        release.status === "building" ||
        release.status === "active" ||
        release.status === "failed"
      )
        refetchSoon(queryClient, keys.git(ref));
      // A deploy takes the service's staged variables live.
      if (release.status === "active")
        refetchSoon(queryClient, keys.serviceLinks(ref));
      invalidatePreviews(queryClient, ref);
      return;
    }
    case "release_event": {
      const line = event.release_event;
      if (!ref || !line) return;
      const detail = keys.release(ref, line.release);
      patchLive(queryClient, detail, () =>
        queryClient.setQueryData<Release>(detail, (old) =>
          !old || old.events?.some((e) => e.seq === line.seq)
            ? old
            : { ...old, events: [...(old.events ?? []), line] },
        ),
      );
      return;
    }
    case "service_status": {
      const status = event.service_status;
      if (!ref || !status) return;
      // A service stopped on purpose (ADR 0050) reports "stopped" until a
      patchLive(queryClient, keys.overview(ref.project), () =>
        patchService(queryClient, ref, (s) => ({
          ...s,
          service: {
            ...s.service,
            status,
            ...(status.state !== "stopped" && {
              stopped_at: undefined,
              stopped_by: undefined,
            }),
          },
        })),
      );
      queryClient.setQueryData<OrgDatabase[]>(databasesKey, (list) =>
        list?.map((d) =>
          d.project === ref.project &&
          d.environment === ref.environment &&
          d.service === ref.service
            ? {
                ...d,
                status,
                ...(status.state !== "stopped" && { stopped_at: undefined }),
              }
            : d,
        ),
      );
      return;
    }
    case "domain": {
      const domain = event.domain;
      if (!ref || !domain) return;
      const removed = event.message === "removed";
      // Events leave out the names of other projects, which you may see.
      if (!removed && domain.paths?.some((p) => p.other_project)) {
        queryClient.invalidateQueries({ queryKey: keys.overview(ref.project) });
        invalidatePreviews(queryClient, ref);
        return;
      }
      const overview = queryClient.getQueryData<ProjectOverview>(
        keys.overview(ref.project),
      );
      const before =
        overview &&
        findService(overview, ref)?.domains.find(
          (d) => d.hostname === domain.hostname,
        );
      patchService(queryClient, ref, (s) => {
        const rest = s.domains.filter((d) => d.hostname !== domain.hostname);
        return { ...s, domains: removed ? rest : [...rest, domain] };
      });
      if (removed || before?.status !== domain.status)
        rereadAddresses(queryClient, ref.project);
      invalidatePreviews(queryClient, ref);
      return;
    }
    case "audit":
      invalidateForAudit(queryClient, event.audit);
      return;
    case "drift":
      queryClient.invalidateQueries({
        queryKey: event.project ? keys.overview(event.project) : keys.servers,
      });
      return;
    case "lagged":
      return;
    case "usage":
      applyUsage(queryClient, event);
      return;
    case "traffic":
      applyTraffic(queryClient, event);
      return;
    case "server":
      applyServer(queryClient, event.server, event.message === "removed");
      return;
    case "alert":
      invalidateStatusPages(queryClient);
      if (event.alert) {
        applyAlertEvent(queryClient, event.alert);
        if (
          event.alert.kind === "new_error" ||
          event.alert.kind === "error_regressed" ||
          event.alert.kind === "error_spike"
        )
          queryClient.invalidateQueries({ queryKey: ["errors"] });
        // longer served (ADR 0112), which no audit event says.
        if (event.alert.kind === "certificate_failed")
          invalidateCertificates(queryClient);
        // opens or turns critical (ADR 0071): its overview and live
        const { kind, project, environment, service, target } = event.alert;
        if (
          (kind === "crash_loop" || kind === "unhealthy") &&
          project &&
          environment &&
          service &&
          target?.release &&
          !event.alert.resolved_at
        ) {
          queryClient.invalidateQueries({ queryKey: keys.overview(project) });
          queryClient.invalidateQueries({
            queryKey: keys.release(
              { project, environment, service },
              target.release,
            ),
          });
        }
      }
      return;
    case "update":
      if (event.update) applyUpdateEvent(queryClient, event.update);
      return;
    case "disk":
      if (event.disk) {
        queryClient.setQueryData(diskKey(event.disk.server), event.disk);
        queryClient.invalidateQueries({ queryKey: ["console", "orgs"] });
        queryClient.invalidateQueries({ queryKey: featuresKey });
      }
      return;
    case "analytics":
      queryClient.invalidateQueries({ queryKey: ["analytics", "status"] });
      queryClient.invalidateQueries({ queryKey: ["analytics", "tracing"] });
      queryClient.invalidateQueries({ queryKey: featuresKey });
      return;
    case "environment_lock":
      // Locked, unlocked or opened for a while (ADR 0044).
      applyLock(queryClient, event);
      return;
    case "server_link":
      if (event.project)
        queryClient.invalidateQueries({
          queryKey: keys.overview(event.project),
        });
      return;
    case "sleep":
      invalidateStatusPages(queryClient);
      patchEnvironment(queryClient, event, (e) => ({
        ...e,
        sleep: event.sleep ?? undefined,
      }));
      return;
    case "access_request":
      if (event.access_request)
        applyAccessRequestEvent(queryClient, event.access_request);
      return;
    case "run":
      if (event.run) {
        applyRunEvent(queryClient, event.run);
        applyJobRunEvent(queryClient, event.run);
      }
      return;
    case "job":
      applyJobEvent(queryClient, event);
      return;
    case "uptime": {
      // An uptime check went up or down (ADR 0055); an outside check's
      invalidateStatusPages(queryClient);
      const update = event.uptime;
      if (!ref || !update) return;
      const state = applyUptimeEvent(queryClient, ref, update);
      patchService(queryClient, ref, (s) =>
        s.uptime ? { ...s, uptime: { ...s.uptime, state } } : s,
      );
      return;
    }
    case "environment_move":
      if (event.move) applyMoveEvent(queryClient, event.move);
      return;
    case "service_move":
      // Services on their way to another project, or there.
      if (event.project)
        queryClient.invalidateQueries({
          queryKey: keys.project(event.project),
        });
      return;
    case "server_drain":
      if (event.drain) applyDrainEvent(queryClient, event.drain);
      return;
    case "cloudflare_redirect":
      // A redirect went live, failed or is gone (ADR 0068).
      if (event.redirect)
        applyRedirectEvent(
          queryClient,
          event.redirect,
          event.message === "removed",
        );
      return;
    case "scan": {
      // An image's scan changed (ADR 0074), once per live service that
      const scan = event.scan;
      if (!ref || !scan) return;
      patchService(queryClient, ref, (s) => ({ ...s, scan }));
      applyScanEvent(queryClient, ref, scan);
      return;
    }
    case "email":
      // A mail moved on (ADR 0079): the console's list, an invite's row.
      if (event.email) applyEmailEvent(queryClient, event.email);
      return;
    case "git": {
      const connection = event.git;
      if (!ref || !connection) return;
      queryClient.setQueryData<components["schemas"]["GitSource"]>(
        keys.git(ref),
        (old) => old && { ...old, connection },
      );
      void queryClient.invalidateQueries({ queryKey: keys.git(ref) });
      applyQueueEvent(queryClient);
      return;
    }
    case "deploy_queue":
      applyQueueEvent(queryClient);
      return;
    case "project_renamed":
      return;
    case "build_log":
      return;
    default:
      event.type satisfies never;
  }
}

function applyLock(queryClient: QueryClient, event: LiveEvent) {
  const lock = event.lock ?? undefined;
  patchEnvironment(queryClient, event, (e) => ({ ...e, lock }));
}

function patchEnvironment(
  queryClient: QueryClient,
  event: LiveEvent,
  patch: (e: Environment) => Environment,
) {
  const { project, environment } = event;
  if (!project || !environment) return;
  queryClient.setQueryData<ProjectOverview>(
    keys.overview(project),
    (o) =>
      o && {
        ...o,
        environments: o.environments.map((env) =>
          env.environment.name === environment
            ? { ...env, environment: patch(env.environment) }
            : env,
        ),
      },
  );
}

function applyServer(
  queryClient: QueryClient,
  server: Server | undefined,
  removed: boolean,
) {
  if (!server) return;
  if (removed) {
    queryClient.setQueryData<Server[]>(keys.servers, (list) =>
      list?.filter((s) => s.id !== server.id),
    );
    return;
  }
  queryClient.setQueryData<Server[]>(keys.servers, (list) =>
    list?.some((s) => s.id === server.id)
      ? list.map((s) =>
          s.id === server.id ? { ...s, ...server, drain: server.drain } : s,
        )
      : list && [...list, server],
  );
  queryClient.setQueryData<ServerDetail>(
    keys.server(server.name),
    (d) =>
      d && {
        ...d,
        server: {
          ...d.server,
          ...server,
          drain: server.drain,
          ...(server.tunnel &&
            d.server.tunnel?.connectors && {
              tunnel: {
                connectors: d.server.tunnel.connectors,
                ...server.tunnel,
              },
            }),
        },
      },
  );
}

const minuteRanges = [
  ["1h", 3_600_000],
  ["24h", 86_400_000],
] as const satisfies readonly (readonly [StatsRange, number])[];

function appendPoint<
  P extends { time: string },
  S extends { resolution_seconds: number; points: P[] },
>(stats: S | undefined, rangeMs: number, point: P): S | undefined {
  if (stats?.resolution_seconds !== 60) return stats;
  const t = Date.parse(point.time);
  const last = stats.points.at(-1);
  if (last && Date.parse(last.time) >= t) return stats;
  const from = t - rangeMs;
  const keep = stats.points.findIndex((p) => Date.parse(p.time) > from);
  const points = keep < 0 ? [] : stats.points.slice(keep);
  return { ...stats, points: [...points, point] };
}

/**
 * A minute's traffic of an environment's services (ADR 0033): a new point
 * on each open 24h view, added to its totals. Paths aren't in the event,
 * and hour points may already hold the minute, so those stay as loaded
 * until the view is fetched again.
 */
function applyTraffic(queryClient: QueryClient, event: LiveEvent) {
  const { project, environment, traffic } = event;
  if (!project || !environment || !traffic?.services) return;
  for (const { service, point } of traffic.services) {
    queryClient.setQueryData<ServiceTraffic>(
      keys.serviceTraffic({ project, environment, service }, "24h"),
      (t) => {
        const next = appendPoint(t, 86_400_000, point);
        return next === t || !next
          ? t
          : { ...next, totals: plus(next.totals, point) };
      },
    );
  }
}

function plus(
  t: ServiceTraffic["totals"],
  p: TrafficPoint,
): ServiceTraffic["totals"] {
  const requests = t.requests + p.requests;
  return {
    ...t,
    requests,
    status_2xx: t.status_2xx + p.status_2xx,
    status_3xx: t.status_3xx + p.status_3xx,
    status_4xx: t.status_4xx + p.status_4xx,
    status_5xx: t.status_5xx + p.status_5xx,
    bytes: t.bytes + p.bytes,
    avg_duration_ms: requests
      ? (t.avg_duration_ms * t.requests + p.avg_duration_ms * p.requests) /
        requests
      : 0,
  };
}

function applyUsage(queryClient: QueryClient, event: LiveEvent) {
  const usage = event.usage;
  if (!usage) return;
  const { server, host, point } = usage;
  if (host && server) {
    queryClient.setQueryData<Server[]>(keys.servers, (list) =>
      list?.map((s) => (s.name === server ? { ...s, usage: host } : s)),
    );
    queryClient.setQueryData<ServerDetail>(
      keys.server(server),
      (d) => d && { ...d, server: { ...d.server, usage: host } },
    );
    if (!point) return;
    for (const [range, ms] of minuteRanges) {
      queryClient.setQueryData<ServerStats>(
        keys.serverStats(server, range),
        (s) =>
          appendPoint(s, ms, {
            time: point,
            cpu_percent: host.cpu_percent,
            memory_used_bytes: host.memory_used_bytes,
            disk_used_bytes: host.disk_used_bytes,
            load1: host.load1,
          }),
      );
    }
    return;
  }
  const { project, environment } = event;
  if (!project || !environment || !usage.services?.length) return;
  const byName = new Map(usage.services.map((s) => [s.service, s.usage]));
  for (const service of byName.keys())
    queryClient.invalidateQueries({
      queryKey: outgoingKey({ project, environment, service }),
      predicate: ({ queryKey }) => !outgoingEnded(queryKey.at(-1)),
    });
  queryClient.setQueryData<ProjectOverview>(
    keys.overview(project),
    (o) =>
      o && {
        ...o,
        environments: o.environments.map((env) =>
          env.environment.name === environment
            ? {
                ...env,
                services: env.services.map((s) => {
                  const u = byName.get(s.service.name);
                  return u ? { ...s, service: { ...s.service, usage: u } } : s;
                }),
              }
            : env,
        ),
      },
  );
  queryClient.setQueriesData<ServerDetail>(
    { queryKey: keys.servers, predicate: (q) => q.queryKey.length === 2 },
    (d) =>
      d && {
        ...d,
        services: d.services.map((s) => {
          const u =
            s.project === project && s.environment === environment
              ? byName.get(s.name)
              : undefined;
          return u ? { ...s, usage: u } : s;
        }),
      },
  );
  queryClient.setQueryData<OrgDatabase[]>(databasesKey, (list) =>
    list?.map((d) => {
      const u =
        d.project === project && d.environment === environment
          ? byName.get(d.service)
          : undefined;
      return u ? { ...d, usage: u } : d;
    }),
  );
  if (!point) return;
  for (const [service, u] of byName) {
    for (const [range, ms] of minuteRanges) {
      queryClient.setQueryData<ServiceStats>(
        keys.serviceStats({ project, environment, service }, range),
        (s) =>
          appendPoint(s, ms, {
            time: point,
            cpu_percent: u.cpu_percent,
            memory_bytes: u.memory_bytes,
            io_read_bytes_per_sec: u.io_read_bytes_per_sec,
            io_write_bytes_per_sec: u.io_write_bytes_per_sec,
          }),
      );
    }
  }
}

function invalidatePreviews(queryClient: QueryClient, ref: ServiceRef) {
  const preview = queryClient
    .getQueryData<ProjectOverview>(keys.overview(ref.project))
    ?.environments.some(
      (e) => e.environment.name === ref.environment && e.environment.preview,
    );
  if (preview) refetchSoon(queryClient, keys.previews(ref.project));
}

const statusPagesKey = ["status-pages"];

/**
 * What a status page says (ADR 0073) is worked out from uptime checks,
 * alerts and sleep on the server, so those events refetch an open
 * editor's page; a page nobody has open is only marked stale.
 */
function invalidateStatusPages(queryClient: QueryClient) {
  queryClient.invalidateQueries({ queryKey: statusPagesKey });
}

/**
 * Refetches what shows uploaded certificates (ADR 0112): their list, and
 * every project's overview, whose domains show the one they are served
 * with. Overviews a call in flight refetches on settle are left to it.
 */
function invalidateCertificates(queryClient: QueryClient) {
  queryClient.invalidateQueries({
    predicate: ({ queryKey }) => {
      const [root, second, part] = queryKey;
      const shows =
        (root === "org" && second === "certificates") ||
        (root === "project" && part === "overview");
      return shows && !refetchedOnSettle(queryKey);
    },
  });
}

function invalidateForAudit(
  queryClient: QueryClient,
  audit: components["schemas"]["AuditEvent"] | undefined,
) {
  const invalidate = (queryKey: QueryKey) => refetchSoon(queryClient, queryKey);
  invalidate(["audit"]);
  if (!audit || auditedReads.has(audit.action)) return;
  if (audit.action === "project.rename") return;
  if (audit.action === "server.rename") {
    queryClient.invalidateQueries({ queryKey: keys.servers, exact: true });
    invalidate(databasesKey);
    // Host check results are listed by server name (ADR 0109).
    invalidate(hostChecksKey);
    queryClient.invalidateQueries({
      predicate: ({ queryKey: [root, , part] }) =>
        root === "project" && (part === "overview" || part === "placements"),
    });
    invalidate(["builders"]);
    invalidate(["org", "environments"]);
    invalidate(["org", "servers"]);
    return;
  }
  if (audit.action.startsWith("job.")) return;
  // The channel decides which releases the Updates page lists.
  if (audit.action === "platform.update_channel") invalidate(updateKey);
  const [kind] = audit.action.split(".");
  if (kind === "project") invalidate(keys.projects);
  if (kind === "token") invalidate(keys.tokens);
  if (kind === "access" || kind === "group" || kind === "agent")
    queryClient.invalidateQueries({
      queryKey: ["data"],
      predicate: (q) =>
        q.queryKey[4] === "info" && !refetchedOnSettle(q.queryKey),
    });
  if (kind === "user") invalidate(keys.users);
  if (kind === "org") invalidate(["console", "orgs"]);
  if (audit.action === "org.slug" || audit.action === "org.delete")
    invalidate(keys.servers);
  if (audit.action === "org.rename" || audit.action === "org.slug") {
    invalidate(keys.orgs);
    queryClient.invalidateQueries({ queryKey: ["org"], exact: true });
  }
  // An uploaded certificate added or removed (ADR 0112): its list, and the
  if (
    audit.action === "certificate.upload" ||
    audit.action === "certificate.remove"
  ) {
    invalidateCertificates(queryClient);
  }
  if (audit.action.startsWith("org.registry_credential"))
    invalidate(["org", "registry-credentials"]);
  // A builder added, changed or removed (ADR 0113, the CLI too): the
  if (kind === "builder") {
    invalidate(["builders"]);
    invalidate(keys.servers);
  }
  if (audit.action.startsWith("alert.channel_")) {
    invalidate(alertKeys.channels("org"));
    invalidate(alertKeys.channels("platform"));
    if (!refetchedOnSettle(alertKeys.vulns))
      void queryClient
        .cancelQueries({ queryKey: alertKeys.vulns })
        .then(() => invalidate(alertKeys.vulns));
  } else if (kind === "alert") invalidate(["alerts"]);
  if (audit.action === "alerts.vulns") invalidate(alertKeys.vulns);
  // The outside heartbeat set, removed or tested (ADR 0097).
  if (kind === "heartbeat") invalidate(alertKeys.heartbeat);
  if (kind === "status_page" || kind === "incident") invalidate(statusPagesKey);
  // An outside uptime check (no project, ADR 0055) added, changed or
  if (kind === "uptime" && !audit.project) invalidate(statusPagesKey);
  // An organization's limit on uptime checks holds for all its services.
  if (
    kind === "uptime" ||
    kind === "preview" ||
    audit.action === "environment.delete" ||
    audit.action.endsWith(".archive")
  )
    queryClient.invalidateQueries({
      predicate: ({ queryKey }) =>
        queryKey.at(-1) === "unchecked" && !refetchedOnSettle(queryKey),
    });
  if (kind === "data") return invalidateForData(queryClient, audit);
  // An import (finished, failed or cut off) replaced what the Data tab shows.
  if (kind === "database" && audit.project && audit.environment)
    invalidate(["data", audit.project, audit.environment]);
  if (audit.action === "template.save" || audit.action === "template.remove")
    invalidate(["app-templates"]);
  if (kind === "backup" && !audit.project) {
    invalidate(backupSettingsKey);
    if (backupCheckActions.has(audit.action))
      queryClient.invalidateQueries({
        predicate: ({ queryKey }) =>
          queryKey[0] === "project" &&
          queryKey.at(-1) === "backups" &&
          !refetchedOnSettle(queryKey),
      });
  }
  if (kind === "registry") invalidate(registryKey);
  // Host check findings dismissed or restored, a check run (ADR 0109):
  if (kind === "server" && audit.action.startsWith("server.host_")) {
    invalidate(hostChecksKey);
    return;
  }
  if (kind === "storage" || kind === "registry") invalidate(storageKey);
  if (
    kind === "cloudflare" ||
    (kind === "server" && audit.action.startsWith("server.tunnel"))
  )
    invalidate(cloudflareKey);
  if (kind === "analytics") invalidateForAnalytics(queryClient, audit);
  // A feature turned on or off, by anyone (ADR 0101).
  if (kind === "analytics" || kind === "tracing" || kind === "scanning")
    invalidate(featuresKey);
  if (kind === "domain" && audit.project)
    invalidate(["analytics", "sites", audit.project]);
  // It also changes which uploaded certificate serves what (ADR 0112).
  if (kind === "domain") invalidate(["org", "certificates"]);
  if (kind === "server") invalidate(["builders"]);
  if (kind === "server" || kind === "environment" || kind === "preview")
    invalidate(keys.servers);
  if (kind === "environment" && audit.project)
    invalidate(keys.placements(audit.project));
  if (audit.action.startsWith("org.environment_") || kind === "environment")
    invalidate(["org", "environments"]);
  // A base domain decides whether its environments get addresses.
  if (audit.action === "server.update")
    queryClient.invalidateQueries({
      predicate: ({ queryKey: [root, , part] }) =>
        root === "project" && part === "overview",
    });
  if (kind === "server") {
    invalidate(["org", "environments"]);
    invalidate(["org", "servers"]);
  }
  // The Security page lists every server (ADR 0109): a server that joined
  if (audit.action === "server.add" || audit.action === "server.join")
    invalidate(hostChecksKey);
  if (audit.action === "server.remove") {
    const name = audit.target.replace(/^server /, "");
    queryClient.setQueryData<HostChecks[]>(hostChecksKey, (list) =>
      list?.filter((s) => s.server !== name),
    );
  }
  if (!audit.project) return;
  invalidate(databasesKey);
  if (audit.action === "service.auto_update") invalidate(["images"]);
  if (kind === "preview" || kind === "previews")
    invalidate(keys.previews(audit.project));
  if (kind === "release") {
    invalidate(keys.overview(audit.project));
    return;
  }
  if (audit.action === "variables.set" && audit.environment) {
    const env = { project: audit.project, environment: audit.environment };
    for (const queryKey of keys.staged(env)) invalidate(queryKey);
    invalidate(keys.overview(audit.project));
    return;
  }
  if (audit.action === "environment.delete" && audit.environment) {
    forgetEnvironment(queryClient, {
      project: audit.project,
      environment: audit.environment,
    });
    invalidate(keys.overview(audit.project));
    return;
  }
  invalidate(
    audit.environment
      ? keys.env({ project: audit.project, environment: audit.environment })
      : keys.project(audit.project),
  );
  invalidate(keys.overview(audit.project));
}

const backupCheckActions: ReadonlySet<string> = new Set([
  "backup.check",
  "backup.checked",
  "backup.check_failed",
  "backup.configure",
]);

const auditedReads: ReadonlySet<string> = new Set([
  "analytics.replay_view",
  "org.variables_reveal",
  // A shell opened (ADR 0111): what it does in the container isn't
  "service.exec",
  "user.login",
  "user.login_failed",
]);

const siteActions: ReadonlySet<string> = new Set([
  "analytics.goal_add",
  "analytics.goal_remove",
  "analytics.funnel_add",
  "analytics.funnel_remove",
]);

/**
 * Refreshes what a Dock Analytics action changed (ADR 0037). A site's
 * views are keyed ["analytics", view, project, site, ...] and a project's
 * sites ["analytics", "sites", project] (features/analytics/data.ts).
 */
function invalidateForAnalytics(
  queryClient: QueryClient,
  audit: components["schemas"]["AuditEvent"],
) {
  const { project, action, target } = audit;
  if (!project) {
    queryClient.invalidateQueries({ queryKey: ["analytics"] });
    return;
  }
  const site = siteActions.has(action) ? target : undefined;
  queryClient.invalidateQueries({
    queryKey: ["analytics"],
    predicate: ({ queryKey: [, , p, s] }) =>
      p === project && (site === undefined || s === site),
  });
  if (site === undefined)
    queryClient.invalidateQueries({ queryKey: ["analytics", "org-sites"] });
  if (action === "analytics.enable")
    queryClient.invalidateQueries({ queryKey: ["analytics", "status"] });
}

const dataParts: Partial<Record<string, readonly string[]>> = {
  "data.query": ["history"],
  "data.propose": ["changesets"],
  "data.reject": ["changesets"],
  "data.approve": ["changesets", "rows"],
  "data.commit": ["changesets", "rows"],
  "data.setup": ["info", "schema"],
};

function invalidateForData(
  queryClient: QueryClient,
  audit: components["schemas"]["AuditEvent"],
) {
  const unclaimed = (queryKey: QueryKey) => !refetchedOnSettle(queryKey);
  if (audit.action === "data.policy") {
    queryClient.invalidateQueries({
      queryKey: ["data"],
      predicate: (q) => q.queryKey[4] === "info" && unclaimed(q.queryKey),
    });
    return;
  }
  const parts = dataParts[audit.action];
  if (!parts || !audit.project || !audit.environment) return;
  queryClient.invalidateQueries({
    queryKey: ["data", audit.project, audit.environment],
    predicate: (q) =>
      parts.includes(String(q.queryKey[4])) && unclaimed(q.queryKey),
  });
}

/**
 * Keeps the cache live while the app shell is mounted. The stream carries
 * one organization's events, so it reconnects when the org changes, and
 * those of an organization already left are ignored.
 */
export function useLiveUpdates() {
  const queryClient = useQueryClient();
  const router = useRouter();
  const org = useOrg();
  const [visit] = useState(orgVisit);
  const [user] = useState(
    () => queryClient.getQueryData(queries.session().queryKey)?.name,
  );
  const recoverOnce = useEffectEvent(async () => {
    try {
      await reconcileProjectNames(queryClient, router, org);
    } finally {
      if (org === currentOrg()) {
        const projects = queryClient
          .getQueryCache()
          .find({ queryKey: keys.projects, exact: true });
        await readAfterGap(queryClient, (q) => q !== projects);
      }
    }
  });
  const gap = useRef({ running: false, again: false });
  const recover = async () => {
    const g = gap.current;
    if (g.running) {
      g.again = true;
      return;
    }
    g.running = true;
    try {
      do {
        g.again = false;
        await recoverOnce();
      } while (g.again);
    } finally {
      g.running = false;
    }
  };
  const attempt = useLiveAttempt();
  useEventStream<LiveEvent>(
    `/api/v1/events${streamQuery(org, user)}`,
    busEvents,
    (_, event) => {
      if (visit !== orgVisit()) return;
      if (event.type === "project_renamed" && event.project_renamed) {
        void followProjectRename(
          queryClient,
          router,
          org,
          event.project_renamed,
        )
          .catch(recover)
          .catch(() => router.invalidate());
      } else if (event.type === "lagged") {
        void recover().catch(() => router.invalidate());
      } else {
        applyLiveEvent(queryClient, event);
      }
      recordLiveEvent(event);
    },
    {
      shared: !!user,
      attempt,
      onReady: (reconnected) => {
        setLiveStatus("live");
        void (
          reconnected
            ? recover()
            : reconcileProjectNames(queryClient, router, org).then(() =>
                rereadQueue(queryClient),
              )
        ).catch(() => router.invalidate());
      },
      onDrop: () => setLiveStatus("dropped"),
      onClose: async () => {
        setLiveStatus("closed");
        const session = await queryClient.fetchQuery({
          ...queries.session(),
          staleTime: 0,
        });
        if (!session) {
          await signedOut(queryClient, router, router.state.location.href);
        } else if (user && session.name !== user) {
          location.reload();
        }
      },
    },
  );
}

const streamQuery = (org: string | undefined, user: string | undefined) => {
  const q = new URLSearchParams({ build_log: "false", ping: "true" });
  if (org) q.set("org", org);
  if (user) q.set("user", user);
  return `?${q}`;
};

export type LogStream = {
  /** Newest first. */
  lines: LogLine[];
  /** True while the stream is open. */
  live: boolean;
  error: string | null;
};

type StreamState = {
  url: string | null;
  lines: LogLine[];
  ended: boolean;
  error: string | null;
};

const noLines: LogLine[] = [];

const fresh = (url: string | null): StreamState => ({
  url,
  lines: noLines,
  ended: false,
  error: null,
});

const newBuffer = (url: string | null) => ({
  url,
  n: 0,
  waiting: lineBuffer<LogLine>(),
});

/**
 * Collects an SSE stream's `line` events into the newest LOG_CAP lines
 * while mounted (and `url` is set), rendered as lineBuffer paces them.
 * `n` counts the lines from 0.
 */
export function useLineStream<T>(
  url: string | null,
  toLine: (data: T, n: number) => LogLine,
): LogStream {
  const [state, setState] = useState(() => fresh(url));
  const buffer = useRef(newBuffer(url));
  const timer = useTimeout();

  const restart = () => {
    timer.clear();
    buffer.current = newBuffer(url);
  };
  useMountEffect(() => restart);

  const flush = () => {
    timer.clear();
    const from = buffer.current.url;
    const lines = buffer.current.waiting.take(performance.now());
    setState((s) => {
      const base = s.url === from ? s : fresh(from);
      return {
        ...base,
        lines: [...lines.toReversed(), ...base.lines].slice(0, LOG_CAP),
      };
    });
  };

  useEventStream<T>(
    url,
    ["line"],
    (_, data) => {
      if (buffer.current.url !== url) restart();
      const line = toLine(data, buffer.current.n++);
      const wait = buffer.current.waiting.push(line, performance.now());
      if (wait !== null) timer.start(flush, wait);
    },
    {
      finite: true,
      onRestart: () => {
        restart();
        setState(fresh(url));
      },
      onClose: (error) => {
        flush();
        setState((s) => ({
          ...(s.url === url ? s : fresh(url)),
          ended: true,
          error,
        }));
      },
    },
  );

  const current = state.url === url ? state : fresh(url);
  return {
    lines: current.lines,
    live: url !== null && !current.ended,
    error: current.error,
  };
}

/** Follows a release's container output: its backlog, then live. */
export const useServiceLogs = (
  ref: ServiceRef,
  release: number | null,
  backlog: Backlog = { tail: 500 },
) =>
  useLineStream<components["schemas"]["LogLine"]>(
    release === null ? null : logsPath(ref, release, backlog),
    (line, n) => ({
      n,
      key: `${release}:${n}`,
      time: line.time,
      stream: line.stream,
      text: line.text,
    }),
  );

/** A release's build (or image pull) output, live until the build ends. */
export const useBuildLog = (ref: ServiceRef, release: number | null) =>
  useLineStream<components["schemas"]["BuildLogLine"]>(
    release === null
      ? null
      : `${serviceUrl(ref)}/releases/${release}/build-log/stream`,
    (line, n) => ({
      n,
      key: `b${line.release}:${line.seq}`,
      time: null,
      stream: "build",
      text: line.text,
    }),
  );
