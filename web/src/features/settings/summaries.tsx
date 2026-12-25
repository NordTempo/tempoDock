import { useSuspenseQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { domainNeedsAttention } from "../../data/problems";
import {
  listenPort,
  useBackups,
  useEnvironment,
  useService,
  useVolumes,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { ago, plural } from "../../ui/format";
import { sitesQuery } from "../analytics/loaders";
import { hourLabel } from "../backups/backups";
import { lastGoodRun } from "../backups/points";
import { repoText, useGitSource } from "../git/api";
import { oldAddresses } from "../service/domainChecks";
import { pathsTo } from "../service/paths";
import { limitText } from "../service/Usage";
import { uptimeChecks } from "../uptime/data";
import { healthOf } from "../uptime/UptimePanel";

type Props = { serviceRef: ServiceRef };

const mono = (text: string) => <span className="font-mono">{text}</span>;

const none = (text: string) => <span className="text-mut">{text}</span>;

/** The parts that are there, with a dot between them. */
function Parts({ of }: { of: Record<string, ReactNode> }) {
  const parts = Object.entries(of).filter(([, part]) => part);
  return parts.map(([key, part], i) => (
    <Fragment key={key}>
      {i > 0 && <span className="text-faint"> · </span>}
      {part}
    </Fragment>
  ));
}

function Source({ serviceRef: ref }: Props) {
  const { service } = useService(ref);
  const source = useGitSource(ref);
  const conn = source.data?.connection;
  if (source.isPending) return null;
  if (source.error) return <span className="text-warn">can't be read</span>;
  if (conn)
    return (
      <Parts
        of={{
          repo: mono(repoText(conn)),
          branch: mono(conn.branch),
          dir: conn.dir && mono(`${conn.dir}/`),
        }}
      />
    );
  return service.image
    ? mono(service.image.replace(/@sha256:.*/, ""))
    : none("what dock deploy sends");
}

function Running({ serviceRef: ref }: Props) {
  const { service } = useService(ref);
  const volumes = useVolumes(ref);
  const limit = (what: "cpu" | "memory") =>
    limitText(service, what).replace(" (default)", "");
  const [cpu, memory] = [limit("cpu"), limit("memory")];
  return (
    <Parts
      of={{
        port: mono(`:${listenPort(service)}`),
        cpu: cpu !== "no limit" && cpu,
        memory: memory !== "no limit" && memory,
        volumes: volumes.length > 0 && (
          <>
            {volumes.length === 1 ? "volume" : "volumes"}{" "}
            {mono(volumes.map((v) => v.mount_path).join(", "))}
          </>
        ),
      }}
    />
  );
}

function Deploys({ serviceRef: ref }: Props) {
  const { service } = useService(ref);
  return (
    <Parts
      of={{
        downtime: service.stateful
          ? "A few seconds of downtime"
          : "No downtime",
        updates: service.auto_update && "updates its image",
        first: service.pre_deploy_command && (
          <>runs {mono(service.pre_deploy_command)} first</>
        ),
      }}
    />
  );
}

function Health({ serviceRef: ref }: Props) {
  const { service } = useService(ref);
  const checks = useSuspenseQuery(uptimeChecks(ref)).data;
  const { word, tone, probe } = healthOf(service);
  return (
    <Parts
      of={{
        word: <span className={tone}>{word}</span>,
        probe: probe && mono(probe),
        uptime: checks.some((c) => c.state === "down") ? (
          <span className="text-fail">an uptime check is down</span>
        ) : (
          checks.length > 0 && plural(checks.length, "uptime check")
        ),
      }}
    />
  );
}

function Domains({ serviceRef: ref }: Props) {
  const { domains } = useService(ref);
  const { services } = useEnvironment(ref);
  const all = [
    ...domains.map((d) => d.hostname),
    ...pathsTo(services, ref.service).map((p) => p.hostname + p.path),
  ];
  const broken = domains.filter(domainNeedsAttention).length;
  const old = oldAddresses(services, ref.service).length;
  if (all.length === 0 && old === 0) return none("none");
  return (
    <Parts
      of={{
        broken: broken > 0 && (
          <span className="text-warn">
            {broken === 1 ? "1 needs a fix" : `${broken} need a fix`}
          </span>
        ),
        old: old > 0 && (
          <span className="text-warn">
            {old === 1 ? "1 app has" : `${old} apps have`} an old address
          </span>
        ),
        names: all.length > 0 && mono(all.slice(0, 2).join(", ")),
        more: all.length > 2 && `${all.length - 2} more`,
      }}
    />
  );
}

function Analytics({ serviceRef: ref }: Props) {
  const { data: sites } = useSuspenseQuery(sitesQuery(ref.project));
  const site = sites.find(
    (s) =>
      !s.archived &&
      s.environment === ref.environment &&
      s.service === ref.service,
  );
  return site ? <>Counts for {site.name}</> : none("not counted");
}

function Backups({ serviceRef: ref }: Props) {
  const backups = useBackups(ref);
  const last = lastGoodRun(backups.runs);
  return (
    <Parts
      of={{
        schedule: backups.schedule.enabled
          ? `Daily at ${hourLabel(backups.schedule.hour)}`
          : none("no daily backup"),
        last: last ? (
          `last good ${ago(last.finished_at ?? last.started_at)}`
        ) : (
          <span className="text-warn">no good backup yet</span>
        ),
        where: !backups.off_box && "this server only",
      }}
    />
  );
}

/** What each section of a service's Settings is set to, for its line. */
export const summaries = {
  source: Source,
  running: Running,
  deploys: Deploys,
  health: Health,
  domains: Domains,
  analytics: Analytics,
  backups: Backups,
  archive: () => null,
};
