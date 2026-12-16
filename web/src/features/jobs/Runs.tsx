import { useSuspenseQueries, useSuspenseQuery } from "@tanstack/react-query";
import { Fragment } from "react";
import { useCanDeploy } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { ago, clock, day } from "../../ui/format";
import { Actor, actorKind, Panel, StateText } from "../../ui/kit";
import { type CommandRun, runQueries } from "../runs/data";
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
}: {
  serviceRef: ServiceRef;
  jobs: Job[];
  open: number | null;
  onOpen: (id: number | null) => void;
}) {
  const canRead = useCanDeploy(ref);
  const once = useSuspenseQuery(runQueries.list(ref)).data;
  const scheduled = useSuspenseQueries({
    queries: jobs.map((j) => jobQueries.runs(ref, j.name)),
    combine: (results) => results.flatMap((r) => r.data),
  });
  const runs = [...once, ...scheduled].sort((a, b) => b.id - a.id);
  if (runs.length === 0) return <p className="text-mut">No runs yet.</p>;
  return (
    <Panel>
      <table>
        <thead>
          <tr>
            <th>Status</th>
            <th>Command</th>
            <th>From</th>
            <th>Started</th>
            <th className="text-right">Took</th>
          </tr>
        </thead>
        <tbody>
          {runs.map((r) => {
            const opened = open === r.id;
            return (
              <Fragment key={r.id}>
                <tr className={opened ? "bg-sel" : undefined}>
                  <td>
                    <StateText state={runState(r)} />
                  </td>
                  <td className="w-full max-w-0">
                    <button
                      type="button"
                      aria-expanded={opened}
                      title={r.command}
                      className="block w-full truncate text-left font-mono hover:text-fg"
                      onClick={() => onOpen(opened ? null : r.id)}
                    >
                      <span aria-hidden className="text-faint">
                        {opened ? "▾" : "▸"}
                      </span>{" "}
                      {r.command}
                    </button>
                  </td>
                  <td>
                    <From run={r} />
                  </td>
                  <td className="font-mono" title={ago(r.started_at)}>
                    {day(r.started_at)} {clock(r.started_at)}
                  </td>
                  <td className="text-right font-mono">
                    {r.status === "skipped" ? "" : took(r)}
                  </td>
                </tr>
                {opened && (
                  <tr>
                    <td colSpan={5} className="pb-3 whitespace-normal">
                      <RunDetail serviceRef={ref} run={r} canRead={canRead} />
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
