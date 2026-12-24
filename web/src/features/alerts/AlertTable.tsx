import { ago, since } from "../../ui/format";
import {
  ErrorText,
  Glyph,
  Long,
  MoreItem,
  MoreMenu,
  Panel,
} from "../../ui/kit";
import { toneText } from "../../ui/status";
import { type Alert, type AlertScope, useResolveAlert } from "./data";
import { AlertLink, alertText } from "./source";

// Alert rows (ADR 0062): what, where, for how long and the button to its

const flag = (scope: AlertScope) => (scope === "platform" ? " --platform" : "");

const severityTone = { critical: "fail", warning: "warn" } as const;

function where(a: Alert) {
  if (a.project && a.environment && a.service) {
    return `${a.project}/${a.environment}/${a.service}`;
  }
  return a.server ?? a.project ?? "";
}

/** Alert rows: what, where, for how long and the button to the fix. */
export function AlertTable({
  scope,
  alerts,
  resolvable,
  brief,
}: {
  scope: AlertScope;
  alerts: Alert[];
  resolvable?: boolean;
  /** Each alert's text on one line (the whole of it in its title). */
  brief?: boolean;
}) {
  return (
    <Panel>
      <table className="max-sm:block">
        <thead className="sr-only">
          <tr>
            <th>Severity</th>
            <th>Alert</th>
            <th>Where</th>
            <th>{resolvable ? "Open for" : "Resolved"}</th>
            <th>Actions</th>
          </tr>
        </thead>
        <tbody className="max-sm:block">
          {alerts.map((a) => (
            <AlertRow
              key={a.id}
              scope={scope}
              alert={a}
              resolvable={resolvable}
              brief={brief}
            />
          ))}
        </tbody>
      </table>
    </Panel>
  );
}

function AlertRow({
  scope,
  alert: a,
  resolvable,
  brief,
}: {
  scope: AlertScope;
  alert: Alert;
  resolvable?: boolean;
  brief?: boolean;
}) {
  const resolve = useResolveAlert();
  const tone = a.resolved_at ? "text-mut" : toneText[severityTone[a.severity]];
  const { text, cli } = alertText(a);
  const age = a.resolved_at
    ? `${since(a.resolved_at)} ago`
    : `open ${since(a.opened_at)}`;
  return (
    <tr className="max-sm:grid max-sm:grid-cols-[24px_minmax(0,1fr)] max-sm:border-b max-sm:border-soft max-sm:pb-2 max-sm:[&>td]:border-0">
      <td className={`w-0 py-2 whitespace-nowrap ${tone}`} title={a.severity}>
        <Glyph char={a.severity === "critical" ? "✕" : "▲"} />
        <span className="sr-only">{a.severity}</span>
      </td>
      <td className="w-full py-2 whitespace-normal sm:min-w-[240px]">
        {a.title}
        {a.count > 1 && <span className="text-mut"> {a.count} times</span>}
        {text && (
          <span
            className={`text-mut ${brief ? "line-clamp-1" : "block"}`}
            title={brief ? text : undefined}
          >
            {text}
          </span>
        )}
        {/* Settling (ADR 0097): the condition cleared, and the alert
            resolves once it has stayed clear. */}
        {a.cleared_at && !a.resolved_at && (
          <span className="block text-ok">
            Clear since {ago(a.cleared_at)}, resolves once it stays clear
          </span>
        )}
        <span className="mt-0.5 block text-xs text-mut sm:hidden">
          {where(a) && <span className="font-mono">{where(a)} · </span>}
          {age}
        </span>
      </td>
      <td className="py-2 pr-7 font-mono text-mut max-sm:hidden">
        <Long className="max-w-[clamp(160px,22vw,340px)]">{where(a)}</Long>
      </td>
      <td className="py-2 whitespace-nowrap text-mut max-sm:hidden">{age}</td>
      <td className="py-1.5 text-right max-sm:col-start-2 max-sm:p-0 max-sm:text-left">
        <span className="inline-flex items-center gap-2 whitespace-nowrap">
          <ErrorText error={resolve.error} />
          <AlertLink alert={a} className="btn sm no-underline" title={cli} />
          {resolvable && (
            <MoreMenu label={`More for: ${a.title}`}>
              {(close) => (
                <MoreItem
                  close={close}
                  disabled={resolve.isPending}
                  cli={`dock alerts resolve ${a.id}${flag(scope)}`}
                  onClick={() => resolve.mutate(a.id)}
                >
                  Resolve
                  <span className="block text-2xs text-faint">
                    Opens again if it's still happening
                  </span>
                </MoreItem>
              )}
            </MoreMenu>
          )}
        </span>
      </td>
    </tr>
  );
}
