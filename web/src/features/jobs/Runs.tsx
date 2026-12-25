import { useQueries, useSuspenseQuery } from "@tanstack/react-query";
import { Fragment } from "react";
import { useCanDeploy } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { ago, clock, day } from "../../ui/format";
import { Actor, actorKind, Button, Panel, StateText } from "../../ui/kit";
import { type CommandRun, isRunning, runQueries } from "../runs/data";
import { RunDetail, runState, took } from "../runs/RunDetail";
import { type Job, jobQueries } from "./data";

function From({ run }: { run: CommandRun }) {
  if (!run.job)
    return <Actor name={run.created_by} kind={actorKind(run.created_by)} />;
  return (
    <span>
      <span className="font-mono">{run.job}</span>
      {run.trigger === "manual" && (
        <span className="text-faint">
          {" "}
          by <Actor name={run.created_by} kind={actorKind(run.created_by)} />
        </span>
      )}
    </span>
  );
}

/**
 * Every run of a service newest first, commands run once and its jobs'
 * runs together; the open one shows its detail under its row.
 */
export function Runs({
  serviceRef: ref,
  jobs,
  open,
  onOpen,
  onAgain,
}: {
  serviceRef: ServiceRef;
  jobs: Job[];
  open: number | null;
  onOpen: (id: number | null) => void;
  /** Puts a command run once back in the command box. */
  onAgain: (command: string) => void;
}) {
  const canRead = useCanDeploy(ref);
  const once = useSuspenseQuery(runQueries.list(ref)).data;
  const scheduled = useQueries({
    queries: jobs.map((j) => jobQueries.runs(ref, j.name)),
    combine: (results) => results.flatMap((r) => r.data ?? []),
  });
  const runs = [...once, ...scheduled].sort((a, b) => b.id - a.id);
  if (runs.length === 0)
    return (
      <p className="text-mut">
        No runs yet. Commands you run and scheduled jobs show here with their
        output.
      </p>
    );
  return (
    <Panel className="@container">
      <table>
        <thead>
          <tr>
            <th>Status</th>
            <th>Command</th>
            <th className="@max-[840px]:hidden">From</th>
            <th className="@max-[840px]:hidden">Started</th>
            <th className="text-right @max-[840px]:hidden">Took</th>
          </tr>
        </thead>
        <tbody>
          {runs.map((r) => {
            const opened = open === r.id;
            return (
              <Fragment key={r.id}>
                <tr
                  className={`cursor-pointer hover:bg-hover ${opened ? "bg-sel" : ""}`}
                  onClick={() => onOpen(opened ? null : r.id)}
                >
                  <td>
                    <StateText state={runState(r)} />
                  </td>
                  <td className="w-full max-w-0">
                    <button
                      type="button"
                      aria-expanded={opened}
                      title={r.command}
                      className="block w-full cursor-pointer truncate text-left font-mono"
                      onClick={(e) => {
                        e.stopPropagation();
                        onOpen(opened ? null : r.id);
                      }}
                    >
                      <span aria-hidden className="text-faint">
                        {opened ? "▾" : "▸"}
                      </span>{" "}
                      {r.command}
                    </button>
                    <span className="block truncate pl-4 text-xs text-mut @min-[840px]:hidden">
                      {[r.job, day(r.started_at), clock(r.started_at), took(r)]
                        .filter(Boolean)
                        .join(" · ")}
                    </span>
                  </td>
                  <td className="@max-[840px]:hidden">
                    <From run={r} />
                  </td>
                  <td
                    className="tabular-nums @max-[840px]:hidden"
                    title={ago(r.started_at)}
                  >
                    {day(r.started_at)} {clock(r.started_at)}
                  </td>
                  <td className="text-right tabular-nums @max-[840px]:hidden">
                    {r.status === "skipped" ? "" : took(r)}
                  </td>
                </tr>
                {opened && (
                  <tr>
                    <td colSpan={5} className="pb-3 whitespace-normal">
                      <RunDetail serviceRef={ref} run={r} canRead={canRead} />
                      {!r.job && canRead && !isRunning(r) && (
                        <Button
                          small
                          className="mt-2"
                          onClick={() => onAgain(r.command)}
                        >
                          Run it again…
                        </Button>
                      )}
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </Panel>
  );
}
