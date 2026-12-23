import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { useApplyChanges } from "../../data/mutations";
import { useProblems } from "../../data/problems";
import { serviceRef, useProjectOverview } from "../../data/queries";
import type { Problem, ServerStatus } from "../../data/types";
import { useOrg } from "../../shell/location";
import { since } from "../../ui/format";
import { Button, ErrorText, Glyph } from "../../ui/kit";
import {
  failurePhrase,
  type GlyphChar,
  healthRestarts,
  isCrashLooping,
  isUnhealthy,
  oomPhrase,
  type Tone,
  toneText,
} from "../../ui/status";
import { AlertLink, alertLabel, alertText } from "../alerts/source";
import { errorSummary } from "../service/releases";
import { hiddenFailures } from "./failed";
import { type Need, needsOf, problemEnvironment, type Trouble } from "./needs";

const actionClass = "btn sm no-underline";

function useAllProblems(project: string): Problem[] {
  const problems = useProblems(project);
  const services = useProjectOverview(project).environments.flatMap(
    (e) => e.services,
  );
  const hidden = hiddenFailures(services);
  if (hidden.size === 0) return problems;
  const extra = services.flatMap((service): Problem[] => {
    const release = hidden.get(service.service.id);
    return release ? [{ kind: "deploy_failed", service, release }] : [];
  });
  const at = problems.findLastIndex((p) => p.kind === "crashed") + 1;
  return [...problems.slice(0, at), ...extra, ...problems.slice(at)];
}

/** What needs someone in a project, worst first. */
export function useNeeds(project: string): Need[] {
  const { environments } = useProjectOverview(project);
  return needsOf(useAllProblems(project), environments);
}

/**
 * The worst tone of each environment's problems, for the marks on the
 * project page's environment switch: a problem in staging shows while
 * production is open.
 */
export function useProblemTones(project: string): Map<string, Tone> {
  const tones = new Map<string, Tone>();
  for (const p of useAllProblems(project)) {
    const where = problemEnvironment(p);
    if (
      !where ||
      (p.kind === "server_offline" && p.environment.server_updating)
    )
      continue;
    const tone: Tone =
      p.kind === "server_offline" ||
      p.kind === "staged" ||
      (p.kind === "alert" && p.alert.severity !== "critical") ||
      (p.kind === "domain" && p.domain.status !== "error")
        ? "warn"
        : "fail";
    if (tones.get(where) !== "fail") tones.set(where, tone);
  }
  return tones;
}

/** Problems, a line each: what is wrong and the one action that helps. */
export function ProblemList({
  problems,
  label,
}: {
  problems: Trouble[];
  label: string;
}) {
  return (
    <ol
      aria-label={label}
      className="grid grid-cols-[auto_minmax(0,1fr)_auto_auto] gap-x-3 [&>li:last-child]:border-b-0"
    >
      {fold(problems).map(({ problem, more }) => (
        <ProblemRow key={problemKey(problem)} problem={problem} more={more} />
      ))}
    </ol>
  );
}

function problemKey(p: Trouble) {
  switch (p.kind) {
    case "server_offline":
      return `server:${p.environment.id}`;
    case "domain":
      return `domain:${p.domain.hostname}`;
    case "alert":
      return `alert:${p.alert.id}`;
    default:
      return `${p.kind}:${p.service.service.id}`;
  }
}

function fold(problems: Trouble[]) {
  const rows: { problem: Trouble; more: number }[] = [];
  const seen = new Map<string, { problem: Trouble; more: number }>();
  for (const problem of problems) {
    if (problem.kind === "alert") {
      const a = problem.alert;
      const id = `${alertLabel(a)}|${a.environment ?? ""}|${a.service ?? ""}`;
      const row = seen.get(id);
      if (row) {
        row.more += 1;
        continue;
      }
      const fresh = { problem, more: 0 };
      seen.set(id, fresh);
      rows.push(fresh);
    } else {
      rows.push({ problem, more: 0 });
    }
  }
  return rows;
}

function ProblemRow({ problem: p, more }: { problem: Trouble; more: number }) {
  const org = useOrg();
  switch (p.kind) {
    case "crashed": {
      const { status, active_release } = p.service.service;
      const ref = serviceRef(p.service.service);
      const time = status.updated_at && since(status.updated_at);
      const staged = p.service.service.pending_changes > 0;
      const looping = isCrashLooping(status);
      const logs = (
        <Link
          to="/$org/$project/$environment/$service/monitor"
          params={{ org, ...ref }}
          className={actionClass}
        >
          Logs
        </Link>
      );
      if (looping || status.state === "crashed") {
        return (
          <Row
            tone="fail"
            glyph={looping ? "↻" : "✕"}
            who={ref.service}
            time={time}
            action={
              staged ? (
                <ApplyStaged
                  project={ref.project}
                  environment={ref.environment}
                />
              ) : (
                logs
              )
            }
          >
            <span className="font-mono">r{active_release}</span>{" "}
            {looping
              ? `is in a crash loop: restarted ${status.restart_count} times, exit ${status.exit_code}${healthRestarts(status)}`
              : `crashed, exit ${status.exit_code}`}
            {status.oom_killed && `, ${oomPhrase(status)}`}.{" "}
            {staged && (
              <span className="text-mut">Changes for it are staged.</span>
            )}
          </Row>
        );
      }
      if (isUnhealthy(status)) {
        return (
          <Row
            tone="fail"
            glyph="✕"
            who={ref.service}
            time={time}
            action={logs}
          >
            <span className="font-mono">r{active_release}</span> runs but fails
            its health check{healthRestarts(status)}.{" "}
            <span className="text-mut">Dock restarts it, with backoff.</span>
          </Row>
        );
      }
      return (
        <Row
          tone="fail"
          glyph="✕"
          who={ref.service}
          time={time}
          action={
            <Link
              to="/$org/$project/$environment/$service"
              hash="releases"
              params={{ org, ...ref }}
              className={actionClass}
            >
              Releases
            </Link>
          }
        >
          <span className="font-mono">r{active_release}</span> has no running
          container. Redeploy or roll back.
        </Row>
      );
    }
    case "deploy_failed": {
      const ref = serviceRef(p.service.service);
      const serving = p.service.service.active_release;
      return (
        <Row
          tone="fail"
          glyph="✕"
          who={ref.service}
          time={since(p.release.created_at)}
          action={
            <Link
              to="/$org/$project/$environment/$service/history/$number"
              params={{ org, ...ref, number: String(p.release.number) }}
              className={actionClass}
            >
              See why
            </Link>
          }
        >
          <span className="font-mono">r{p.release.number}</span>{" "}
          {failurePhrase(p.release)}:{" "}
          <span className="font-mono">{errorSummary(p.release)}</span>.{" "}
          {serving && (
            <span className="text-ok">r{serving} is still serving.</span>
          )}
        </Row>
      );
    }
    case "backup_failed": {
      const ref = serviceRef(p.service.service);
      const at = p.backup.finished_at ?? p.backup.started_at;
      const error = p.backup.error?.replace(/[\s:.]+$/, "");
      return (
        <Row
          tone="fail"
          glyph="✕"
          who={ref.service}
          time={since(at)}
          action={
            <Link
              to="/$org/$project/$environment/$service/settings"
              hash="backups"
              params={{ org, ...ref }}
              className={actionClass}
            >
              See why
            </Link>
          }
        >
          its latest backup failed
          {error && (
            <>
              : <span className="font-mono">{error}</span>
            </>
          )}
          .
        </Row>
      );
    }
    case "domain": {
      const ref = serviceRef(p.service.service);
      const record = p.domain.dns_records?.[0];
      const error = p.domain.status === "error";
      return (
        <Row
          tone={error ? "fail" : "warn"}
          glyph={error ? "✕" : "▲"}
          who={p.domain.hostname}
          time={since(p.domain.created_at)}
          action={
            <Link
              to="/$org/$project/$environment/$service/settings"
              hash="domains"
              params={{ org, ...ref }}
              className={actionClass}
            >
              {error ? "Domains" : "Show record"}
            </Link>
          }
        >
          {!error && record ? (
            <>
              waits for DNS: it needs{" "}
              {record.type === "A" ? "an A record" : "a CNAME"} to{" "}
              <span className="font-mono">{record.value}</span>.
            </>
          ) : (
            <>
              has an error
              {p.domain.status_reason && `: ${p.domain.status_reason}`}.
            </>
          )}
        </Row>
      );
    }
    case "alert": {
      const a = p.alert;
      const critical = a.severity === "critical";
      const { text, cli } = alertText(a);
      return (
        <Row
          tone={critical ? "fail" : "warn"}
          glyph={critical ? "✕" : "▲"}
          time={since(a.opened_at)}
          action={<AlertLink alert={a} className={actionClass} title={cli} />}
        >
          {a.title}.{text && <span className="text-mut"> {text}</span>}
          {more > 0 && (
            <span className="text-warn-text"> And {more} more like it.</span>
          )}
        </Row>
      );
    }
    case "server_offline": {
      const { server, server_status } = p.environment;
      return (
        <Row
          tone="warn"
          glyph="▲"
          who={server ? `Server ${server}` : ""}
          action={server && <ServerLink server={server} />}
        >
          {server ? "" : "Its server "}
          {serverWords[server_status]}
        </Row>
      );
    }
  }
}

/** The button to a server's page, for those who see servers. */
export const ServerLink = ({ server }: { server: string }) => (
  <Link
    to="/console/servers/$server"
    params={{ server }}
    className={actionClass}
  >
    Server
  </Link>
);

const serverWords = {
  offline: "is not reachable. Its services keep running but can't be deployed.",
  incompatible:
    "runs a dock too old for this control plane. Its services keep running, but nothing deploys there until it is upgraded.",
  joining: "hasn't connected yet. Nothing deploys there until it does.",
  revoked: "is revoked. Its services keep running, but nothing deploys there.",
  online: "is online.",
} satisfies Record<ServerStatus, string>;

function ApplyStaged({
  project,
  environment,
}: {
  project: string;
  environment: string;
}) {
  const apply = useApplyChanges();
  return (
    <span className="flex items-center gap-2">
      <ErrorText error={apply.error} />
      <Button
        primary
        small
        disabled={apply.isPending}
        onClick={() => apply.mutate({ project, environment })}
      >
        Apply changes
      </Button>
    </span>
  );
}

function Row({
  tone,
  glyph,
  who,
  time,
  action,
  children,
}: {
  tone: Tone;
  glyph: GlyphChar;
  who?: string;
  time?: string | false;
  action: ReactNode;
  children: ReactNode;
}) {
  return (
    <li className="col-span-full grid grid-cols-subgrid items-center border-b border-line py-2">
      <span className={`pl-0.5 ${toneText[tone]}`}>
        <Glyph char={glyph} />
      </span>
      <span className="min-w-0">
        {who && <span className="font-semibold">{who}</span>} {children}
      </span>
      <span className="text-right text-xs whitespace-nowrap text-faint">
        {time}
      </span>
      <span className="justify-self-end">{action}</span>
    </li>
  );
}
