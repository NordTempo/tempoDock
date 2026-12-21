import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIsAdmin } from "../../data/queries";
import { shellArg } from "../../ui/format";
import { focusOnMount } from "../../ui/hooks";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  Scroll,
  SectionHead,
  StateText,
} from "../../ui/kit";
import { AlertSetupHint } from "../alerts/SetupHint";
import { AdvancedEdit, CheckHistory, DownFields } from "../uptime/Advanced";
import { type DownSettings, defaultDown, downFlags } from "../uptime/data";
import {
  checkState,
  IntervalEdit,
  LastProbe,
  percent,
  StatusEdit,
  Strip,
} from "../uptime/UptimePanel";
import {
  type OutsideCheck,
  statusQueries,
  useAddOutsideCheck,
  useRemoveOutsideCheck,
  useUpdateOutsideCheck,
} from "./data";

// The organization's checks of sites outside Dock (ADR 0055), under its

const floor = 60;

const outsideIntervals = [
  [60, "1m"],
  [300, "5m"],
  [900, "15m"],
  [3600, "1h"],
] as const;

/** The Outside checks section of Status. */
export function OutsideChecks() {
  const admin = useIsAdmin();
  const checks = useSuspenseQuery(statusQueries.outside()).data;
  const [adding, setAdding] = useState(false);
  const [added, setAdded] = useState<number | null>(null);
  return (
    <section aria-labelledby="outside-checks" className="flex flex-col gap-3">
      <SectionHead
        id="outside-checks"
        right={
          admin &&
          !adding && (
            <Button small onClick={() => setAdding(true)}>
              Check a URL
            </Button>
          )
        }
      >
        Outside checks
      </SectionHead>
      <AlertSetupHint about="down" />
      <datalist id="outside-check-statuses">
        <option value="200" />
        <option value="2xx" />
        <option value="3xx" />
      </datalist>
      {adding && (
        <AddOutside
          onAdded={(id) => {
            setAdded(id);
            setAdding(false);
          }}
          onCancel={() => setAdding(false)}
        />
      )}
      {checks.length === 0 && !adding && (
        <p className="text-mut">
          No outside checks. Check a URL that Dock doesn't run, to be alerted
          when it is down or to show it on a status page.
        </p>
      )}
      {checks.length > 0 && (
        <Scroll>
          <table className="w-full">
            <thead>
              <tr>
                <th>State</th>
                <th>URL</th>
                <th className="max-sm:hidden">Every</th>
                <th className="max-sm:hidden">Expects</th>
                <th className="max-sm:hidden">Last 24 hours</th>
                <th className="text-right max-sm:hidden">24h</th>
                <th className="text-right max-sm:hidden">30d</th>
                <th className="max-sm:hidden">Last probe</th>
                <th className="max-sm:hidden">Used by</th>
                <th>
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {checks.map((c) => (
                <OutsideRow
                  key={c.id}
                  check={c}
                  admin={admin}
                  fresh={c.id === added}
                />
              ))}
            </tbody>
          </table>
        </Scroll>
      )}
      <CheckHistory checks={checks} />
    </section>
  );
}

const usedBy = (c: OutsideCheck) =>
  c.used_by.map((u) => `${u.page} / ${u.component}`).join(", ");

function OutsideRow({
  check: c,
  admin,
  fresh,
}: {
  check: OutsideCheck;
  admin: boolean;
  fresh: boolean;
}) {
  const remove = useRemoveOutsideCheck();
  const update = useUpdateOutsideCheck();
  const [confirming, setConfirming] = useState(false);
  const [advanced, setAdvanced] = useState(false);
  const p = c.last_probe;
  const cli = `dock uptime remove ${c.id} --outside`;
  return (
    <>
      <tr className={fresh ? "[&>td]:bg-sel" : ""}>
        <td>
          <StateText state={checkState(c.state)} />
        </td>
        <td className="w-full max-sm:whitespace-normal sm:max-w-0 sm:min-w-[200px]">
          <span className="block font-mono break-all sm:truncate" title={c.url}>
            {c.url.replace(/^https:\/\//, "").replace(/^([^/]+)\/$/, "$1")}
          </span>
          <span
            className={`block text-xs sm:hidden ${p && !p.up ? "text-fail" : "text-mut"}`}
          >
            {p && c.uptime_24h !== undefined && (
              <>{percent(c.uptime_24h)} in 24 h · </>
            )}
            <LastProbe check={c} />
          </span>
        </td>
        <td className="whitespace-nowrap max-sm:hidden">
          {admin ? (
            <IntervalEdit
              check={c}
              useUpdate={useUpdateOutsideCheck}
              targetFlags="--outside"
              floor={floor}
            />
          ) : (
            <span className="font-mono">{c.interval_seconds}s</span>
          )}
        </td>
        <td className="whitespace-nowrap max-sm:hidden">
          {admin ? (
            <StatusEdit
              check={c}
              useUpdate={useUpdateOutsideCheck}
              targetFlags="--outside"
            />
          ) : (
            <span className="font-mono">{c.expect_status}</span>
          )}
        </td>
        <td className="max-sm:hidden">
          <Strip series={c.series} />
        </td>
        <td className="text-right font-mono max-sm:hidden">
          {percent(c.uptime_24h)}
        </td>
        <td className="text-right font-mono max-sm:hidden">
          {percent(c.uptime_30d)}
        </td>
        <td
          className={`min-w-[150px] whitespace-normal max-sm:hidden ${p && !p.up ? "text-fail" : "text-mut"}`}
        >
          <LastProbe check={c} />
        </td>
        <td className="min-w-[140px] whitespace-normal text-sec max-sm:hidden">
          {usedBy(c) || <span className="text-mut">not used</span>}
        </td>
        <td className="w-px py-1 text-right whitespace-nowrap">
          {admin && (
            <MoreMenu label={`Check of ${c.url}`}>
              {(close) => (
                <>
                  <MoreItem
                    close={close}
                    cli={`dock uptime update ${c.id} --outside --failures <n>`}
                    onClick={() => setAdvanced(true)}
                  >
                    Advanced…
                  </MoreItem>
                  <MoreItem
                    close={close}
                    danger
                    cli={cli}
                    onClick={() => setConfirming(true)}
                  >
                    Remove check…
                  </MoreItem>
                </>
              )}
            </MoreMenu>
          )}
          {confirming && (
            <Confirm
              danger
              action="Remove check"
              title={`Remove the check of ${c.url}?`}
              cli={cli}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(c, { onSuccess: () => setConfirming(false) })
              }
              onCancel={() => {
                remove.reset();
                setConfirming(false);
              }}
            >
              Dock stops probing it, and its history goes with it.
              {c.used_by.length > 0 &&
                ` These components no longer show it: ${usedBy(c)}.`}
            </Confirm>
          )}
        </td>
      </tr>
      {advanced && (
        <tr>
          <td colSpan={10} className="whitespace-normal">
            <span className="mb-2 flex flex-wrap items-center gap-2.5 text-sec sm:hidden">
              Every
              <IntervalEdit
                check={c}
                useUpdate={useUpdateOutsideCheck}
                targetFlags="--outside"
                floor={floor}
              />
              Expects
              <StatusEdit
                check={c}
                useUpdate={useUpdateOutsideCheck}
                targetFlags="--outside"
              />
            </span>
            <AdvancedEdit
              check={c}
              update={update}
              cli={`dock uptime update ${c.id} --outside`}
              onClose={() => {
                update.reset();
                setAdvanced(false);
              }}
            />
          </td>
        </tr>
      )}
    </>
  );
}

const control = "h-[34px]";

function AddOutside({
  onAdded,
  onCancel,
}: {
  onAdded: (id: number) => void;
  onCancel: () => void;
}) {
  const add = useAddOutsideCheck();
  const [url, setUrl] = useState("");
  const [status, setStatus] = useState("200");
  const [intervalS, setIntervalS] = useState(60);
  const [down, setDown] = useState<DownSettings>(defaultDown);
  const [advanced, setAdvanced] = useState(false);
  const typed = url.trim();
  return (
    <form
      aria-label="Check a URL outside Dock"
      className="flex flex-col gap-1.5"
      onKeyDown={(e) => e.key === "Escape" && onCancel()}
      onSubmit={(e) => {
        e.preventDefault();
        add.mutate(
          {
            url: typed,
            expect_status: status,
            interval_seconds: intervalS,
            ...down,
          },
          { onSuccess: (c) => onAdded(c.id) },
        );
      }}
    >
      <span className="flex flex-wrap items-end gap-2.5">
        <label className="flex flex-col gap-1 max-sm:w-full">
          <span className="text-xs text-sec">URL</span>
          <input
            ref={focusOnMount}
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            placeholder="https://status.example.com/"
            className={`field w-[320px] max-w-full font-mono max-sm:w-full ${control}`}
          />
        </label>
        <label
          className="flex flex-col gap-1"
          title="The answer that counts as up"
        >
          <span className="text-xs text-sec">Up when it answers</span>
          <input
            value={status}
            onChange={(e) => setStatus(e.target.value.trim())}
            list="outside-check-statuses"
            className={`field w-[96px] font-mono ${control}`}
          />
        </label>
        <label className="flex flex-col gap-1">
          <span className="text-xs text-sec">Every</span>
          <select
            value={intervalS}
            onChange={(e) => setIntervalS(Number(e.target.value))}
            className={`field min-w-[96px] ${control}`}
          >
            {outsideIntervals.map(([s, label]) => (
              <option key={s} value={s}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <Act
          primary
          type="submit"
          className={control}
          cli={[
            `dock uptime add ${typed ? shellArg(typed) : "<url>"} --outside --status ${shellArg(status)} --interval ${intervalS}s`,
            ...downFlags(down),
          ].join(" ")}
          disabled={!typed || add.isPending}
          reason={typed ? undefined : "type a URL first"}
        >
          Check a URL
        </Act>
        <Button className={control} onClick={onCancel}>
          Cancel
        </Button>
        <button
          type="button"
          className="lnk self-center"
          aria-expanded={advanced}
          onClick={() => setAdvanced(!advanced)}
        >
          {advanced ? "▾" : "▸"} Advanced
        </button>
        <ErrorText error={add.error} />
      </span>
      {advanced && <DownFields value={down} onChange={setDown} />}
    </form>
  );
}
