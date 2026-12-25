import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { createContext, useContext, useState } from "react";
import { useIsAdmin } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { ago, plural } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
  SectionHead,
} from "../../ui/kit";
import { AddChannel } from "./AddChannel";
import { AlertTable } from "./AlertTable";
import {
  type Alert,
  type AlertChannel,
  type AlertScope,
  fetchAlerts,
  scopeFlag,
  scopeQuery,
  useAlertChannels,
  useAllAlerts,
  useOpenAlerts,
  useRemoveAlertChannel,
  useSetAlertChannelErrors,
  useSetVulnAlerts,
  useTestAlertChannel,
  useVulnAlerts,
  type VulnAlerts,
} from "./data";
import { Heartbeat } from "./Heartbeat";

// Alerts (ADR 0062): open alerts (worst first), recent history, and the

const HISTORY = 50;
const MAX = 500;

const Scope = createContext<AlertScope>("org");

const useOlderAlerts = (scope: AlertScope, enabled: boolean) =>
  useQuery({
    queryKey: ["alerts", scope, "all", MAX],
    queryFn: () => fetchAlerts({ ...scopeQuery(scope), all: true, limit: MAX }),
    enabled,
  });

/**
 * The console's Alerts page (operators, the platform's alerts): the lists
 * and the settings on one page. An organization's are split: the lists
 * in its Inbox, the settings under Settings, Alerts (ADR 0076).
 */
export function AlertsPage({ scope }: { scope: AlertScope }) {
  return (
    <>
      <PageBar title="Alerts" />
      <Page>
        <AlertLists scope={scope} />
        <AlertSettings scope={scope} />
      </Page>
    </>
  );
}

/**
 * Open alerts, worst first, one row each with the button that leads to
 * the fix; error alerts live on the Errors page instead. Resolved ones fold under
 * a line that shows them, only when there are some. `skip` leaves some
 * out: the Inbox's access request alerts, which its own section lists for
 * admins. `title` heads the open ones ("Alerts" in the Inbox).
 */
export function AlertLists({
  scope,
  skip,
  title = "Open",
}: {
  scope: AlertScope;
  skip?: (a: Alert) => boolean;
  title?: string;
}) {
  const kept = (alerts: Alert[]) =>
    skip ? alerts.filter((a) => !skip(a)) : alerts;
  const org = useOrg();
  const open = kept(useOpenAlerts(scope));
  const recent = useAllAlerts(scope);
  const [shown, setShown] = useState(false);
  const [more, setMore] = useState(false);
  const older = useOlderAlerts(scope, more);
  const resolved = kept(older.data ?? recent)
    .filter((a) => a.resolved_at)
    .sort((a, b) => (b.resolved_at ?? "").localeCompare(a.resolved_at ?? ""))
    .slice(0, more ? MAX : HISTORY);
  return (
    <Scope.Provider value={scope}>
      <section aria-labelledby="open">
        <SectionHead
          id="open"
          aside={open.length > 0 && open.length}
          right={
            scope === "org" && (
              <Link
                to="/$org/settings/alerts"
                params={{ org }}
                className="btn sm"
              >
                Where alerts go
              </Link>
            )
          }
        >
          {title}
        </SectionHead>
        {open.length > 0 ? (
          <AlertTable scope={scope} alerts={open} resolvable />
        ) : (
          <p className="py-2 text-mut">No open alerts.</p>
        )}
      </section>
      {resolved.length > 0 && (
        <section aria-labelledby="history">
          <SectionHead
            id="history"
            aside={!shown && resolved.length}
            right={
              <>
                {shown && !more && (
                  <Act
                    small
                    cli={`dock alerts --all --limit ${MAX}${scopeFlag(scope)}`}
                    onClick={() => setMore(true)}
                  >
                    Show up to {MAX}
                  </Act>
                )}
                <Button
                  small
                  aria-expanded={shown}
                  onClick={() => setShown(!shown)}
                >
                  {shown ? "Hide" : "Show"}
                </Button>
              </>
            }
          >
            {shown && (more || resolved.length === HISTORY)
              ? `Last ${more ? MAX : HISTORY} resolved`
              : "Resolved"}
          </SectionHead>
          {shown && <AlertTable scope={scope} alerts={resolved} />}
          {older.error && (
            <ErrorBlock error={older.error} onRetry={() => older.refetch()} />
          )}
        </section>
      )}
    </Scope.Provider>
  );
}

/**
 * Where alerts go and what alerts: an org's vulnerability setting
 * (ADR 0074) and, for its admins, its channels; the platform's channels
 * and its outside heartbeat (ADR 0097) on the console.
 */
export function AlertSettings({ scope }: { scope: AlertScope }) {
  const admin = useIsAdmin();
  return (
    <Scope.Provider value={scope}>
      {scope === "org" && <VulnerabilityAlerts admin={admin} />}
      {(scope === "platform" || admin) && <Channels />}
      {scope === "platform" && <Heartbeat />}
    </Scope.Provider>
  );
}

const vulnWords: Record<VulnAlerts, string> = {
  critical: "Alert on new critical vulnerabilities in live images",
  high: "Alert on new critical and high vulnerabilities in live images",
  off: "No alerts on vulnerabilities",
};

/**
 * The org's one vulnerability alert setting (ADR 0074, mock S): what
 * alerts now, and for admins a way to change it.
 */
function VulnerabilityAlerts({ admin }: { admin: boolean }) {
  const alert = useVulnAlerts();
  const set = useSetVulnAlerts();
  const [editing, setEditing] = useState<VulnAlerts>();
  return (
    <section aria-labelledby="vulns" className="flex flex-col gap-1.5">
      <SectionHead id="vulns">Vulnerabilities</SectionHead>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-line pt-2.5">
        {editing ? (
          <>
            <select
              aria-label="Vulnerability alerts"
              value={editing}
              onChange={(e) => setEditing(e.target.value as VulnAlerts)}
              className="py-[5px] text-sm"
            >
              {(Object.keys(vulnWords) as VulnAlerts[]).map((k) => (
                <option key={k} value={k}>
                  {vulnWords[k]}
                </option>
              ))}
            </select>
            <Act
              small
              primary
              cli={`dock alerts vulns ${editing}`}
              disabled={set.isPending}
              onClick={() =>
                set.mutate(editing, { onSuccess: () => setEditing(undefined) })
              }
            >
              Save
            </Act>
            <Button small onClick={() => setEditing(undefined)}>
              Cancel
            </Button>
            <ErrorText error={set.error} />
          </>
        ) : (
          <>
            <span>{vulnWords[alert]}</span>
            {admin && (
              <Act
                small
                cli="dock alerts vulns critical|high|off"
                onClick={() => setEditing(alert)}
              >
                Edit
              </Act>
            )}
          </>
        )}
      </div>
      <p className="text-xs text-mut">
        Resolved by itself when the release that has them is replaced by one
        that doesn't, or they're ignored. No reminders: standing findings live
        on the Images page.
      </p>
    </section>
  );
}

function Channels() {
  const scope = useContext(Scope);
  const channels = useAlertChannels(scope);
  const [adding, setAdding] = useState(false);
  return (
    <section aria-labelledby="channels" className="flex flex-col gap-2">
      <SectionHead
        id="channels"
        right={
          !adding && (
            <Button small onClick={() => setAdding(true)}>
              Add channel
            </Button>
          )
        }
      >
        Channels
      </SectionHead>
      {channels.length > 0 ? (
        <Panel className="@container">
          <table>
            <thead className="@max-[560px]:hidden">
              <tr>
                <th>Channel</th>
                <th>Sends</th>
                <th>Last sent</th>
                <th>
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {channels.map((ch) => (
                <ChannelRow key={ch.name} channel={ch} />
              ))}
            </tbody>
          </table>
        </Panel>
      ) : (
        !adding && (
          <p className="py-2 text-mut">
            No channels: alerts only show here and in{" "}
            <span className="font-mono">dock alerts{scopeFlag(scope)}</span>.
          </p>
        )
      )}
      {adding && <AddChannel scope={scope} onClose={() => setAdding(false)} />}
    </section>
  );
}

const renotifyText = (m: number) =>
  m % 60 === 0 ? `every ${m / 60} h` : `every ${m} min`;

function ChannelRow({ channel: ch }: { channel: AlertChannel }) {
  const scope = useContext(Scope);
  const test = useTestAlertChannel(scope);
  const remove = useRemoveAlertChannel(scope);
  const setErrors = useSetAlertChannelErrors(scope);
  const [confirming, setConfirming] = useState(false);
  const result = test.data;
  return (
    <tr className="@max-[560px]:flex @max-[560px]:flex-col @max-[560px]:gap-1 @max-[560px]:border-b @max-[560px]:border-line @max-[560px]:py-2.5 @max-[560px]:*:border-0 @max-[560px]:*:p-0">
      <td className="py-2 align-top whitespace-normal">
        <div className="font-mono">{ch.name}</div>
        <div className="text-xs break-all text-mut">
          {ch.kind} · <span className="font-mono">{ch.target}</span>
        </div>
      </td>
      <td className="py-2 align-top">
        {ch.min_severity} and up
        <span className="text-mut">
          {ch.renotify_minutes > 0
            ? `, reminds ${renotifyText(ch.renotify_minutes)}`
            : ", no reminders"}
        </span>
        {scope === "org" && (
          <label
            className="flex items-center gap-1.5 text-xs text-mut"
            title={`dock alerts channel set ${ch.name} --errors${ch.errors ? "=false" : ""}`}
          >
            <input
              type="checkbox"
              checked={ch.errors}
              disabled={setErrors.isPending}
              onChange={(e) =>
                setErrors.mutate({ channel: ch.name, errors: e.target.checked })
              }
            />
            and new, back and spiking errors
          </label>
        )}
        <ErrorText error={setErrors.error} />
      </td>
      <td className="py-2 align-top whitespace-normal">
        <span className="text-mut">
          {ch.last_sent_at ? ago(ch.last_sent_at) : "never"}
        </span>
        {!!ch.failures && (
          <div className="max-w-[420px] text-xs break-words text-fail">
            ✕ {plural(ch.failures, "try", "tries")} failed since
            {ch.last_error && `: ${ch.last_error}`}
          </div>
        )}
      </td>
      <td className="py-1.5 text-right align-top">
        <span className="inline-flex items-center gap-3">
          {result && (
            <span
              className={result.ok ? "text-ok" : "text-fail"}
              title={result.error}
            >
              {result.ok ? "Sent" : "Not sent"}
            </span>
          )}
          <ErrorText error={test.error} />
          <Act
            small
            cli={`dock alerts channel test ${ch.name}${scopeFlag(scope)}`}
            disabled={test.isPending}
            onClick={() => test.mutate(ch.name)}
          >
            Send test
          </Act>
          <MoreMenu label={`${ch.name} actions`}>
            {(close) => (
              <MoreItem
                close={close}
                danger
                cli={`dock alerts channel remove ${ch.name}${scopeFlag(scope)}`}
                onClick={() => setConfirming(true)}
              >
                Remove {ch.name}
              </MoreItem>
            )}
          </MoreMenu>
          {confirming && (
            <Confirm
              danger
              action={`Remove ${ch.name}`}
              cli={`dock alerts channel remove ${ch.name}${scopeFlag(scope)}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(ch.name, {
                  onSuccess: () => setConfirming(false),
                })
              }
              onCancel={() => {
                remove.reset();
                setConfirming(false);
              }}
            >
              Alerts stop going to <b>{ch.name}</b> ({ch.target}).
            </Confirm>
          )}
        </span>
      </td>
    </tr>
  );
}
