import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useRollback } from "../../data/mutations";
import { useCanDeploy, useReleases, useService } from "../../data/queries";
import type { Release, ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { since } from "../../ui/format";
import {
  Act,
  Actor,
  actorKind,
  Button,
  Confirm,
  ErrorText,
  Panel,
  StateText,
} from "../../ui/kit";
import { releaseState, releaseWhat, servingState } from "../../ui/status";
import { type GitSkip, gitDeployCli, shortSha, useGitDeploy } from "../git/api";
import { dockBuilt } from "./builtImage";
import {
  copiedConfig,
  errorSummary,
  imageLabel,
  releaseDiff,
  rollbackLosses,
  servesCopyOf,
  shortImage,
} from "./releases";

/**
 * Release history: one line per release (what, short image unless Dock
 * built it, who, when),
 * a failure's cause under it in full, Details on a failed row and a small
 * Roll back button on every superseded row (left out while a deploy runs,
 * and where the serving release already is a copy of it). Pushes skipped
 * for the service's watch paths sit between them by time, with Deploy.
 */
export function ReleasesTable({
  serviceRef: ref,
  releases,
  skipped = [],
  deploying,
  quiet,
}: {
  serviceRef: ServiceRef;
  releases: Release[];
  skipped?: GitSkip[];
  /** Rollback is locked while a deploy is in flight. */
  deploying: boolean;
  /**
   * The Overview's short list: a failure's chip, not its error, which
   * Needs attention already says (ADR 0076).
   */
  quiet?: boolean;
}) {
  const org = useOrg();
  // A stopped service's active release serves nothing (ADR 0050), and it
  const { service } = useService(ref);
  const live = servingState(service);
  const mayDeploy = useCanDeploy(ref);
  const [confirming, setConfirming] = useState<number | null>(null);
  const gitDeploy = useGitDeploy(ref);
  const target = releases.find((r) => r.number === confirming);
  const serving = releases.find((r) => r.status === "active");
  if (releases.length === 0 && skipped.length === 0) {
    return <p className="text-mut">Not deployed yet.</p>;
  }
  const rows: { at: number; r?: Release; s?: GitSkip }[] = [
    ...releases.map((r) => ({ at: Date.parse(r.created_at), r })),
    ...skipped.map((s) => ({ at: Date.parse(s.at), s })),
  ].sort((a, b) => b.at - a.at);
  const page = (r: Release) => ({
    to: "/$org/$project/$environment/$service/releases/$number" as const,
    params: { org, ...ref, number: String(r.number) },
  });
  return (
    <>
      <Panel className="@container">
        <table className="table-fixed">
          <colgroup>
            <col className="w-[46px] @min-[740px]:w-[68px]" />
            <col className="w-[92px] @min-[740px]:w-[116px]" />
            <col />
            <col className="w-[200px] @max-[740px]:hidden" />
            <col className="w-[48px] @max-[740px]:hidden" />
            <col className="w-[96px] @min-[480px]:w-[124px]" />
          </colgroup>
          <thead>
            <tr>
              <th>
                <span className="@max-[740px]:sr-only">Release</span>
              </th>
              <th>Status</th>
              <th>What</th>
              <th className="@max-[740px]:hidden">By</th>
              <th className="@max-[740px]:hidden">Age</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {rows.map(({ r, s }) => {
              if (s) {
                const sha = shortSha(s.commit.sha);
                return (
                  <tr key={`skip-${s.commit.sha}`} className="text-mut">
                    <td className="font-mono">–</td>
                    <td>
                      <StateText
                        state={{ tone: "mut", glyph: "○", label: "skipped" }}
                      />
                    </td>
                    <td className="whitespace-normal">
                      <span className="line-clamp-2 break-words">
                        push <span className="font-mono">{sha}</span>{" "}
                        {s.commit.message}
                      </span>
                      <div
                        className="line-clamp-2 text-xs break-words"
                        title={s.reason}
                      >
                        {s.reason}
                      </div>
                    </td>
                    <td
                      className="truncate @max-[740px]:hidden"
                      title={s.commit.author}
                    >
                      {s.commit.author}
                    </td>
                    <td className="text-faint @max-[740px]:hidden">
                      {since(s.at)}
                    </td>
                    <td className="py-[6px] text-right">
                      {mayDeploy && (
                        <Act
                          small
                          cli={gitDeployCli(ref, s.commit.sha)}
                          aria-label={`Deploy skipped push ${sha}`}
                          disabled={gitDeploy.isPending}
                          onClick={() => gitDeploy.mutate(s.commit.sha)}
                        >
                          Deploy
                        </Act>
                      )}
                    </td>
                  </tr>
                );
              }
              if (!r) return null;
              const image = imageLabel(r);
              return (
                <tr key={r.id} className="group">
                  <td className="font-mono">
                    <Link
                      {...page(r)}
                      className="-my-[4px] inline-flex min-h-[24px] min-w-[24px] items-center hover:underline"
                    >
                      r{r.number}
                    </Link>
                  </td>
                  <td>
                    <StateText
                      state={
                        r.status === "active"
                          ? { ...live, label: live.label.replace(/,.*/, "") }
                          : releaseState(r.status)
                      }
                    />
                  </td>
                  <td className="whitespace-normal">
                    <span
                      className="line-clamp-2 break-words"
                      title={`${releaseWhat(r)} ${image}`}
                    >
                      {releaseWhat(r)}
                      {!dockBuilt(image) && (
                        <>
                          {" "}
                          <span className="font-mono text-xs whitespace-nowrap text-mut @max-[740px]:block @max-[740px]:truncate">
                            {shortImage(image)}
                          </span>
                        </>
                      )}
                    </span>
                    <span className="block truncate text-xs text-faint @min-[740px]:hidden">
                      {since(r.created_at)} · {r.created_by}
                    </span>
                    {r.status === "failed" && r.error && !quiet && (
                      // (ADR 0071), else the error; the title has the error.
                      <div
                        className="text-xs break-words whitespace-normal text-fail"
                        title={r.error}
                      >
                        {r.diagnosis?.rule
                          ? r.diagnosis.summary
                          : errorSummary(r)}
                      </div>
                    )}
                  </td>
                  <td
                    className="truncate @max-[740px]:hidden"
                    title={r.created_by}
                  >
                    <Actor name={r.created_by} kind={actorKind(r.created_by)} />
                  </td>
                  <td className="text-faint @max-[740px]:hidden">
                    {since(r.created_at)}
                  </td>
                  <td className="py-[6px] text-right">
                    {r.status === "failed" && (
                      <Link {...page(r)} className="btn sm">
                        Details
                      </Link>
                    )}
                    {r.status === "superseded" && servesCopyOf(serving, r) && (
                      <span
                        className="text-xs text-faint"
                        title={`r${serving?.number} already runs r${r.number}'s image and config`}
                      >
                        same as serving
                      </span>
                    )}
                    {r.status === "superseded" &&
                      mayDeploy &&
                      !deploying &&
                      !servesCopyOf(serving, r) && (
                        <Button
                          small
                          title={`dock rollback ${r.number} -p ${ref.project} -s ${ref.service} -e ${ref.environment}`}
                          aria-label={`Roll back to r${r.number}`}
                          onClick={() => setConfirming(r.number)}
                        >
                          Roll back
                        </Button>
                      )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </Panel>
      <ErrorText error={gitDeploy.error} />
      {target && (
        <RollbackConfirm
          serviceRef={ref}
          target={target}
          serving={serving}
          blocked={deploying}
          onDone={() => setConfirming(null)}
        />
      )}
    </>
  );
}

/**
 * Asks before rolling back: why this release in one line, then what the
 * service loses (a volume no longer mounted, variables removed) in red,
 * the new release and any downtime, and every change against the serving
 * release (folded when losses lead). One style wherever it opens: the header, the releases table
 * and a release's page.
 */
export function RollbackConfirm({
  serviceRef: ref,
  target,
  serving,
  blocked,
  onDone,
}: {
  serviceRef: ServiceRef;
  target: Release;
  serving: Release | undefined;
  /** A deploy in flight; the button waits. */
  blocked?: boolean;
  onDone: () => void;
}) {
  const rollback = useRollback();
  const stateful = useService(ref).service.stateful;
  const skipped = useReleases(ref).filter(
    (r) =>
      r.status === "superseded" &&
      r.number > target.number &&
      servesCopyOf(serving, r),
  );
  const from = serving ? `r${serving.number}` : undefined;
  const changes = serving ? releaseDiff(serving, target) : [];
  const losses = serving ? rollbackLosses(serving, target) : [];
  const failed = useReleases(ref).filter(
    (r) =>
      r.status === "failed" &&
      r.number > target.number &&
      r.number < (serving?.number ?? 0),
  );
  const names = (rs: Release[]) => rs.map((r) => `r${r.number}`).join(", ");
  const passed = [
    skipped.length > 0 &&
      `${names(skipped)} ${skipped.length === 1 ? "matches" : "match"} ${from}`,
    failed.length > 0 && `${names(failed)} failed`,
  ].filter(Boolean);
  return (
    <Confirm
      danger={losses.length > 0}
      title={`Roll back ${ref.service} to r${target.number}?`}
      action={`Roll back to r${target.number}`}
      cli={`dock rollback ${target.number} -p ${ref.project} -s ${ref.service} -e ${ref.environment}`}
      pending={blocked || rollback.isPending}
      error={rollback.error}
      onConfirm={() =>
        rollback.mutate({ ref, to: target.number }, { onSuccess: onDone })
      }
      onCancel={() => {
        rollback.reset();
        onDone();
      }}
    >
      {passed.length > 0 && (
        <p className="mb-3 text-mut">
          r{target.number} is the last release that served and differs from{" "}
          {from}. {passed.join(" and ")}.
        </p>
      )}
      {losses.length > 0 && (
        <div className="mb-3 rounded-ctl border border-fail-edge bg-fail-bg px-3 py-2">
          <p className="font-semibold text-fail">
            {ref.service} loses {losses.length === 1 ? "this" : "these"}
          </p>
          <ul className="mt-1 flex flex-col gap-1 text-fg">
            {losses.map((text) => (
              <li key={text}>{text}</li>
            ))}
          </ul>
        </div>
      )}
      <p>
        A new release of <b>{ref.service}</b> in {ref.environment} with r
        {target.number}'s image and settings.{" "}
        {from &&
          (stateful ? (
            <>
              <b>{ref.service} is down for a few seconds</b> while {from} stops
              and the new one starts: only one copy can use its volume at a
              time.
            </>
          ) : (
            `${from} keeps serving until the new release passes its health check.`
          ))}
      </p>
      {serving && (
        <details open={losses.length === 0} className="mt-3 text-xs">
          <summary className="cursor-pointer text-mut">
            {changes.length === 0
              ? `Same as ${from}`
              : `All ${changes.length} ${changes.length === 1 ? "change" : "changes"} from ${from}`}
          </summary>
          <div className="mt-1 flex flex-col gap-0.5">
            {changes.length === 0 ? (
              <span className="text-mut">
                Same image, settings and variable names; variable values return
                to r{target.number}'s.
              </span>
            ) : (
              changes.map((c) => (
                <span key={c.what + c.text} className="font-mono break-words">
                  {c.what === "added" ? (
                    <>
                      <span className="text-ok">+ back</span> {c.text}
                    </>
                  ) : c.what === "removed" ? (
                    <>
                      <span className="text-fail">− removed</span> {c.text}
                    </>
                  ) : (
                    <>
                      <span className="text-warn">~ changed</span> {c.text}
                    </>
                  )}
                </span>
              ))
            )}
          </div>
        </details>
      )}
      <p className="mt-2 font-mono text-2xs text-faint">
        {copiedConfig(target)}
      </p>
    </Confirm>
  );
}
