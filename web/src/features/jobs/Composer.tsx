import { Link } from "@tanstack/react-router";
import { useState } from "react";
import {
  useDeployBlock,
  useService,
  useVolumes,
  useWhyNot,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Act, Check, ErrorText } from "../../ui/kit";
import { type RunVolumes, useRunCommand } from "../runs/data";
import { DEFAULT_TIMEOUT, quote, timeouts } from "../runs/RunDetail";
import { useSetJob } from "./data";
import {
  jobNameError,
  localZone,
  ScheduleFields,
  scheduleOk,
  useSchedulePreview,
} from "./Schedule";

const volumeModes: [RunVolumes, string][] = [
  ["read", "read-only"],
  ["none", "none"],
  ["write", "write"],
];

const seg = (on: boolean) =>
  `cursor-pointer px-3 py-1 text-ctl font-medium has-focus-visible:outline-2 has-focus-visible:-outline-offset-2 ${on ? "bg-sel text-fg" : "text-mut hover:text-fg"}`;

/**
 * The top of a service's Jobs tab: one command box that runs a command
 * once (ADR 0048) or, switched to On a schedule, adds it as a job (ADR
 * 0054). A run opens in the runs list (onStarted); a new job joins the
 * jobs table.
 */
export function Composer({
  serviceRef: ref,
  onStarted,
}: {
  serviceRef: ServiceRef;
  onStarted: (id: number) => void;
}) {
  const org = useOrg();
  const { service } = useService(ref);
  const applied = useVolumes(ref).some((v) => !v.pending);
  const denied = useWhyNot("deploy", ref);
  const blocked = useDeployBlock(ref);
  const run = useRunCommand();
  const set = useSetJob();
  const [scheduled, setScheduled] = useState(false);
  const [command, setCommand] = useState("");
  const [timeout, setTimeoutSeconds] = useState<number>(DEFAULT_TIMEOUT);
  const [volumes, setVolumes] = useState<RunVolumes>("read");
  const [snapshot, setSnapshot] = useState(true);
  const [name, setName] = useState("");
  const [schedule, setSchedule] = useState("");
  const [timezone, setTimezone] = useState(localZone);

  const tz = timezone.trim() || "UTC";
  const preview = useSchedulePreview(schedule, tz);
  const nameError = jobNameError(name);
  const mounts = !scheduled && applied && !service.template;
  const writes = mounts && volumes === "write";
  const reason =
    denied ??
    (scheduled
      ? undefined
      : !service.active_release
        ? "Deploy first: a command runs in the active release's image"
        : blocked);
  const trimmed = command.trim();
  const limit = timeouts.find(([s]) => s === timeout)?.[1];
  const word = trimmed ? quote(trimmed) : "<command>";
  const target = `-s ${ref.service} -e ${ref.environment}`;
  const cli = (
    scheduled
      ? [
          `dock job set ${name || "NAME"} ${target}`,
          `--schedule ${schedule.trim() ? quote(schedule.trim()) : "'0 3 * * *'"}`,
          tz !== "UTC" && `--timezone ${tz}`,
          timeout !== DEFAULT_TIMEOUT && `--timeout ${limit}`,
          `-- ${word}`,
        ]
      : [
          `dock run ${target} --detach`,
          mounts && volumes !== "read" && `--volumes ${volumes}`,
          writes && !snapshot && "--no-snapshot",
          timeout !== DEFAULT_TIMEOUT && `--timeout ${limit}`,
          `-- ${word}`,
        ]
  )
    .filter(Boolean)
    .join(" ");
  const missing = !trimmed
    ? "type a command first"
    : !scheduled
      ? undefined
      : !name
        ? "name the job first"
        : nameError
          ? nameError
          : !scheduleOk(preview)
            ? "fix the schedule first"
            : undefined;
  const pending = run.isPending || set.isPending;

  return (
    <form
      aria-label={scheduled ? "New job" : "Run a command"}
      className="flex flex-col gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        if (reason || missing || pending) return;
        if (scheduled) {
          set.mutate(
            {
              ref,
              name,
              req: {
                schedule: schedule.trim(),
                timezone: tz,
                command: trimmed,
                timeout_seconds: timeout,
              },
            },
            {
              onSuccess: () => {
                setCommand("");
                setName("");
                setSchedule("");
              },
            },
          );
          return;
        }
        run.mutate(
          {
            ref,
            req: {
              command: trimmed,
              ...(timeout !== DEFAULT_TIMEOUT && { timeout_seconds: timeout }),
              ...(mounts && { volumes }),
              ...(writes && !snapshot && { no_snapshot: true }),
            },
          },
          { onSuccess: (r) => onStarted(r.id) },
        );
      }}
    >
      <div className="rounded-ctl border border-field focus-within:border-info">
        <label className="flex items-baseline gap-2.5 px-3 py-2.5 font-mono">
          <span aria-hidden className="text-off">
            $
          </span>
          <textarea
            aria-label="Command"
            placeholder={
              scheduled
                ? "a command, e.g. node scripts/cleanup.js"
                : "a command, e.g. npm run migrate"
            }
            spellCheck={false}
            autoComplete="off"
            maxLength={16_384}
            rows={command.includes("\n") ? 4 : 1}
            disabled={!!reason}
            value={command}
            onChange={(e) => setCommand(e.target.value)}
            onKeyDown={(e) => {
              if (e.key !== "Enter" || e.shiftKey || e.nativeEvent.isComposing)
                return;
              e.preventDefault();
              e.currentTarget.form?.requestSubmit();
            }}
            className="min-w-0 flex-1 resize-none bg-transparent outline-none placeholder:text-off"
          />
        </label>
        <div className="flex flex-wrap items-center gap-x-3.5 gap-y-2 border-t border-line px-3 py-2">
          <fieldset className="inline-flex overflow-hidden rounded-ctl border border-edge">
            <legend className="sr-only">When</legend>
            {(
              [
                [false, "Once"],
                [true, "On a schedule"],
              ] as const
            ).map(([on, label]) => (
              <label key={label} className={seg(scheduled === on)}>
                <input
                  type="radio"
                  name="composer-when"
                  className="sr-only"
                  checked={scheduled === on}
                  onChange={() => setScheduled(on)}
                />
                {label}
              </label>
            ))}
          </fieldset>
          {scheduled && (
            <>
              <input
                aria-label="Job name"
                placeholder="nightly-cleanup"
                spellCheck={false}
                autoComplete="off"
                maxLength={40}
                value={name}
                disabled={!!reason}
                onChange={(e) => setName(e.target.value)}
                className="field w-44 font-mono"
              />
              {nameError && <span className="text-fail">{nameError}</span>}
              <ScheduleFields
                id="composer-schedule"
                schedule={schedule}
                timezone={timezone}
                onSchedule={setSchedule}
                onTimezone={setTimezone}
                preview={preview}
                readOnly={!!reason}
              />
            </>
          )}
          <label className="flex items-center gap-1.5">
            <span className="text-faint">Stop after</span>
            <select
              className="field font-mono"
              value={timeout}
              disabled={!!reason}
              onChange={(e) => setTimeoutSeconds(Number(e.target.value))}
            >
              {timeouts.map(([seconds, label]) => (
                <option key={seconds} value={seconds}>
                  {label}
                </option>
              ))}
            </select>
          </label>
          {mounts && (
            <label className="flex items-center gap-1.5">
              <span className="text-faint">Volumes</span>
              <select
                className="field"
                value={volumes}
                disabled={!!reason}
                onChange={(e) =>
                  setVolumes(
                    volumeModes.find(
                      ([mode]) => mode === e.target.value,
                    )?.[0] ?? "read",
                  )
                }
              >
                {volumeModes.map(([mode, label]) => (
                  <option key={mode} value={mode}>
                    {label}
                  </option>
                ))}
              </select>
            </label>
          )}
          {writes && (
            <Check
              label="Snapshot volumes first"
              title="Snapshot the volumes before the run; a failed snapshot refuses it"
              checked={snapshot}
              disabled={!!reason}
              onChange={setSnapshot}
            />
          )}
          <span className="ml-auto flex items-center gap-2.5">
            {scheduled ? (
              <span className="text-xs text-faint">
                or <code>[[jobs]]</code> in dock.toml
              </span>
            ) : (
              service.active_release && (
                <span className="text-xs text-faint">
                  in r{service.active_release} ·{" "}
                  <Link
                    to="/$org/$project/$environment/$service/settings"
                    params={{ org, ...ref }}
                    search={{ edit: "start_command" }}
                    className="text-info underline underline-offset-2"
                  >
                    start command
                  </Link>
                </span>
              )
            )}
            <Act
              primary
              type="submit"
              cli={cli}
              disabled={!!reason || !!missing || pending}
              reason={reason}
              title={missing}
            >
              {scheduled ? "Add job" : "Run"}
            </Act>
          </span>
        </div>
      </div>
      {writes && (
        <p className="text-warn">
          Mounts read-write next to the running {ref.service}: only for storage
          that takes a second writer.
        </p>
      )}
      <ErrorText error={scheduled ? set.error : run.error} />
    </form>
  );
}
