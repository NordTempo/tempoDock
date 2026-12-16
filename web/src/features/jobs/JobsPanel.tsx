import { Fragment, useState } from "react";
import {
  useCanDeploy,
  useDeployBlock,
  useService,
  useWhyNot,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { clock, day } from "../../ui/format";
import { Act, actorLabel, Confirm, ErrorText, Panel } from "../../ui/kit";
import { DEFAULT_TIMEOUT, quote, timeouts } from "../runs/RunDetail";
import { describeCron, knownZone, nextTimes, parseCron } from "./cron";
import {
  type Job,
  useRemoveJob,
  useRunJob,
  useSetJob,
  useSetJobEnabled,
} from "./data";
import {
  localZone,
  ScheduleFields,
  scheduleOk,
  useSchedulePreview,
  zoned,
} from "./Schedule";

/**
 * A service's scheduled jobs (ADR 0054) in a table with Enable and Run
 * now; a job opened under its row shows who set it and its editor. Run
 * now hands the new run to onRan. Job events keep it current.
 */
export function JobsPanel({
  serviceRef: ref,
  jobs,
  onRan,
}: {
  serviceRef: ServiceRef;
  jobs: Job[];
  onRan: (id: number) => void;
}) {
  const [opened, setOpened] = useState<string | null>(null);
  const denied = useWhyNot("deploy", ref);
  const canDeploy = denied === undefined;
  const blocked = useDeployBlock(ref);
  const { service } = useService(ref);
  const run = useRunJob();
  const enable = useSetJobEnabled();
  const runBlock = denied
    ? denied
    : !service.active_release
      ? "Deploy first"
      : blocked;
  return (
    <div className="flex flex-col gap-1.5">
      <Panel>
        <table>
          <thead>
            <tr>
              <th>Job</th>
              <th>Schedule</th>
              <th>Next</th>
              <th>Source</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {jobs.map((j) => {
              const open = j.name === opened;
              const words = describeCron(j.schedule);
              const next = nextOf(j);
              const pending = (m: {
                isPending: boolean;
                variables?: { name: string };
              }) => m.isPending && m.variables?.name === j.name;
              return (
                <Fragment key={j.name}>
                  <tr
                    className={`${open ? "bg-sel" : ""} ${j.enabled ? "" : "text-faint"}`}
                  >
                    <td>
                      <button
                        type="button"
                        aria-expanded={open}
                        className={`font-mono hover:text-fg ${open ? "text-fg" : ""}`}
                        onClick={() => setOpened(open ? null : j.name)}
                      >
                        <span aria-hidden className="text-faint">
                          {open ? "▾" : "▸"}
                        </span>{" "}
                        {j.name}
                      </button>
                    </td>
                    <td className="w-full">
                      {words && <span className="mr-2">{words}</span>}
                      <span className="font-mono text-faint">
                        {j.schedule} · {j.timezone}
                      </span>
                    </td>
                    <td
                      className="font-mono"
                      title={
                        next && `${when(next)} in your time (${localZone()})`
                      }
                    >
                      {j.enabled
                        ? next
                          ? `${zoned(new Date(next), j.timezone)} ${j.timezone}`
                          : ""
                        : "off"}
                    </td>
                    <td>{j.source === "repo" ? "dock.toml" : "api"}</td>
                    <td className="text-right">
                      <span className="inline-flex gap-1.5">
                        <Act
                          small
                          className="min-w-[68px] justify-center"
                          cli={`dock job ${j.enabled ? "disable" : "enable"} ${j.name} ${target(ref)}`}
                          disabled={!canDeploy || pending(enable)}
                          title={denied}
                          onClick={() =>
                            enable.mutate({
                              ref,
                              name: j.name,
                              enabled: !j.enabled,
                            })
                          }
                        >
                          {j.enabled ? "Disable" : "Enable"}
                        </Act>
                        <Act
                          small
                          cli={`dock job run ${j.name} ${target(ref)}`}
                          disabled={!!runBlock || pending(run)}
                          title={runBlock}
                          onClick={() =>
                            run.mutate(
                              { ref, name: j.name },
                              { onSuccess: (r) => onRan(r.id) },
                            )
                          }
                        >
                          Run now
                        </Act>
                      </span>
                    </td>
                  </tr>
                  {open && (
                    <tr>
                      <td colSpan={5} className="pt-3 pb-5">
                        <JobDetail key={j.name} serviceRef={ref} job={j} />
                      </td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
          </tbody>
        </table>
      </Panel>
      {!service.active_release && (
        <p className="text-mut">
          Deploy first: jobs run in the active release's image, and are skipped
          until there is one.
        </p>
      )}
      <ErrorText error={run.error ?? enable.error} />
    </div>
  );
}

const when = (iso: string) =>
  new Date(iso).toDateString() === new Date().toDateString()
    ? clock(iso)
    : `${day(iso)} ${clock(iso)}`;

function nextOf(job: Job) {
  if (!job.enabled) return undefined;
  const now = Date.now();
  if (job.next_at && Date.parse(job.next_at) > now) return job.next_at;
  const parsed = parseCron(job.schedule);
  if ("error" in parsed || !knownZone(job.timezone)) return job.next_at;
  return nextTimes(parsed.schedule, job.timezone, now, 1)[0]?.toISOString();
}

const target = (ref: ServiceRef) => `-s ${ref.service} -e ${ref.environment}`;

function JobDetail({
  serviceRef: ref,
  job,
}: {
  serviceRef: ServiceRef;
  job: Job;
}) {
  const canDeploy = useCanDeploy(ref);
  const remove = useRemoveJob();
  const [confirming, setConfirming] = useState(false);
  const cli = `dock job remove ${job.name} ${target(ref)}`;
  return (
    <section aria-label={`Job ${job.name}`} className="flex flex-col gap-3">
      <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
        <span className="text-xs text-faint">
          {job.source === "repo"
            ? "from dock.toml"
            : `set by ${actorLabel(job.created_by)} · ${day(job.updated_at)}`}
        </span>
        {job.source === "api" && canDeploy && (
          <span className="ml-auto">
            <Act danger small cli={cli} onClick={() => setConfirming(true)}>
              Remove
            </Act>
          </span>
        )}
      </div>
      {confirming && (
        <Confirm
          action="Remove"
          danger
          cli={cli}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate({ ref, name: job.name })}
          onCancel={() => setConfirming(false)}
        >
          Remove <span className="font-mono">{job.name}</span> and its history?
        </Confirm>
      )}
      <Editor key={job.updated_at} serviceRef={ref} job={job} />
    </section>
  );
}

function duration(seconds: number) {
  const h = Math.floor(seconds / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = seconds % 60;
  return `${h ? `${h}h` : ""}${m ? `${m}m` : ""}${s || seconds === 0 ? `${s}s` : ""}`;
}

const ALLOW_DEFAULT = 4;
const CONCURRENCY = Array.from({ length: 15 }, (_, i) => i + 2);

function Editor({
  serviceRef: ref,
  job,
}: {
  serviceRef: ServiceRef;
  job: Job;
}) {
  const canDeploy = useCanDeploy(ref);
  const set = useSetJob();
  const [schedule, setSchedule] = useState(job.schedule);
  const [timezone, setTimezone] = useState(job.timezone);
  const [command, setCommand] = useState(job.command);
  const [timeout, setTimeoutSeconds] = useState(job.timeout_seconds);
  const [overlap, setOverlap] = useState(job.overlap);
  const [concurrency, setConcurrency] = useState(job.concurrency);

  const fromFile = job.source === "repo";
  const readOnly = fromFile || !canDeploy;
  const tz = timezone.trim() || "UTC";
  const trimmed = command.trim();
  const preview = useSchedulePreview(schedule, tz);
  const changed =
    schedule !== job.schedule ||
    tz !== job.timezone ||
    trimmed !== job.command ||
    timeout !== job.timeout_seconds ||
    overlap !== job.overlap ||
    concurrency !== job.concurrency;
  const valid = !!trimmed && scheduleOk(preview);

  const offered: (readonly [number, string])[] = timeouts.some(
    ([s]) => s === timeout,
  )
    ? [...timeouts]
    : [...timeouts, [timeout, duration(timeout)] as const].sort(
        ([a], [b]) => a - b,
      );
  const cli = [
    `dock job set ${job.name} ${target(ref)}`,
    `--schedule ${schedule.trim() ? quote(schedule.trim()) : "'0 3 * * *'"}`,
    tz !== "UTC" && `--timezone ${tz}`,
    timeout !== DEFAULT_TIMEOUT && `--timeout ${duration(timeout)}`,
    overlap === "allow" &&
      (concurrency === ALLOW_DEFAULT
        ? "--overlap allow"
        : `--concurrency ${concurrency}`),
    `-- ${trimmed ? quote(trimmed) : "<command>"}`,
  ]
    .filter(Boolean)
    .join(" ");

  const label = "text-faint";
  return (
    <form
      aria-label={`Schedule of ${job.name}`}
      className="grid grid-cols-[100px_minmax(0,1fr)] items-center gap-x-3 gap-y-2"
      onSubmit={(e) => {
        e.preventDefault();
        if (readOnly || !valid || !changed) return;
        set.mutate({
          ref,
          name: job.name,
          req: {
            schedule: schedule.trim(),
            timezone: tz,
            command: trimmed,
            timeout_seconds: timeout,
            overlap,
            concurrency,
            enabled: job.enabled,
          },
        });
      }}
    >
      <label htmlFor="job-schedule" className={label}>
        Schedule
      </label>
      <ScheduleFields
        id="job-schedule"
        schedule={schedule}
        timezone={timezone}
        onSchedule={setSchedule}
        onTimezone={setTimezone}
        preview={preview}
        readOnly={readOnly}
      />
      <label htmlFor="job-command" className={label}>
        Command
      </label>
      <textarea
        id="job-command"
        placeholder="a command, e.g. node scripts/cleanup.js"
        spellCheck={false}
        autoComplete="off"
        maxLength={16_384}
        rows={trimmed.includes("\n") ? 4 : 1}
        readOnly={readOnly}
        value={command}
        onChange={(e) => setCommand(e.target.value)}
        className="field resize-y font-mono"
      />
      <label htmlFor="job-timeout" className={label}>
        Stop after
      </label>
      <span className="flex flex-wrap items-center gap-2.5">
        <select
          id="job-timeout"
          className="field font-mono"
          value={timeout}
          disabled={readOnly}
          onChange={(e) => setTimeoutSeconds(Number(e.target.value))}
        >
          {offered.map(([seconds, text]) => (
            <option key={seconds} value={seconds}>
              {text}
            </option>
          ))}
        </select>
        <label className="flex items-center gap-2.5">
          <span className="text-faint">If still running</span>
          <select
            className="field"
            value={overlap}
            disabled={readOnly}
            onChange={(e) => {
              const allow = e.target.value === "allow";
              setOverlap(allow ? "allow" : "skip");
              setConcurrency(allow ? ALLOW_DEFAULT : 1);
            }}
          >
            <option value="skip">skip</option>
            <option value="allow">run anyway</option>
          </select>
        </label>
        {overlap === "allow" && (
          <label className="flex items-center gap-2.5">
            <span className="text-faint">up to</span>
            <select
              className="field font-mono"
              value={concurrency}
              disabled={readOnly}
              onChange={(e) => setConcurrency(Number(e.target.value))}
            >
              {CONCURRENCY.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
            </select>
            <span className="text-faint">at once</span>
          </label>
        )}
      </span>
      <span />
      <span className="flex flex-wrap items-center gap-2.5">
        {fromFile ? (
          <span className="text-mut">
            From dock.toml: change it there and deploy. It can be disabled and
            run now here.
          </span>
        ) : !canDeploy ? (
          <span className="text-mut">Changing jobs needs deploy access.</span>
        ) : (
          <>
            <Act
              primary
              type="submit"
              cli={cli}
              disabled={!valid || !changed || set.isPending}
              reason={
                !trimmed
                  ? "type a command first"
                  : !valid
                    ? "fix the schedule first"
                    : !changed
                      ? "nothing changed yet"
                      : undefined
              }
            >
              Save
            </Act>
            <ErrorText error={set.error} />
          </>
        )}
      </span>
    </form>
  );
}
