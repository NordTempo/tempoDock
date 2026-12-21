import type { ReactNode } from "react";
import { typedValue } from "../../data/typed";
import type {
  EnvRef,
  PendingChanges,
  Variable,
  VariableChange,
} from "../../data/types";
import {
  formatSetting,
  isSettingKey,
  settingLabel,
} from "../settings/settings";
import { stagedDomain } from "./apply";

/** One staged change in words, with the service it belongs to (null: shared). */
export type StagedLine = {
  id: string;
  kind: "service" | "variable" | "setting" | "volume" | "domain";
  mark: string;
  owner: string | null;
  body: ReactNode;
  note?: string;
};

const marks: Record<VariableChange["action"], string> = {
  add: "+",
  update: "~",
  remove: "−",
};

/**
 * An environment's staged changes as lines, for the Apply review and the
 * Deploy window. Values show only for variables `revealed` has, or that
 * were typed in this tab; `variables` finds the services that override a
 * shared one.
 */
export function stagedLines(
  env: EnvRef,
  changes: PendingChanges,
  {
    revealed = [],
    variables = [],
  }: { revealed?: VariableChange[]; variables?: Variable[] } = {},
): StagedLine[] {
  const values = new Map(
    revealed.map((c) => [`${c.service ?? ""}:${c.key}`, c]),
  );
  return [
    ...changes.services.map((c) => ({
      id: `c:${c.service}`,
      kind: "service" as const,
      mark: marks[c.action],
      owner: c.service,
      body: (
        <>
          service{" "}
          <span className="text-mut">
            {c.action === "add"
              ? "(created when applied)"
              : "(archived when applied)"}
          </span>
        </>
      ),
      note: c.summary,
    })),
    ...changes.variables.map((c) => {
      const v = values.get(`${c.service ?? ""}:${c.key}`);
      const overriders =
        c.scope === "environment"
          ? variables
              .filter(
                (x) => x.scope === "service" && x.key === c.key && x.service,
              )
              .map((x) => x.service)
          : [];
      return {
        id: `v:${c.service ?? ""}:${c.key}`,
        kind: "variable" as const,
        mark: marks[c.action],
        owner: c.scope === "environment" ? null : (c.service ?? null),
        body: (
          <>
            {c.key}{" "}
            {c.action === "update" && v ? (
              <>
                <span className="text-fail">{v.old}</span> →{" "}
                <span className="text-ok">{v.new}</span>
              </>
            ) : c.action === "remove" ? (
              <span className="text-fail line-through">{v?.old ?? "••••"}</span>
            ) : (
              <span className="text-ok">
                {v?.new ?? typedValue(env, c.service, c.key) ?? "••••"}
              </span>
            )}
          </>
        ),
        note: overriders.length
          ? `${overriders.join(", ")} ${overriders.length === 1 ? "keeps its" : "keep their"} override`
          : undefined,
      };
    }),
    ...changes.settings.map((s) => ({
      id: `s:${s.service}:${s.field}`,
      kind: "setting" as const,
      mark: "~",
      owner: s.service,
      body: isSettingKey(s.field) ? (
        <>
          {settingLabel[s.field]}{" "}
          <span className="text-fail">{formatSetting(s.field, s.old)}</span> →{" "}
          <span className="text-ok">{formatSetting(s.field, s.new)}</span>
        </>
      ) : (
        <>
          {s.field} {s.old} → {s.new}
        </>
      ),
    })),
    ...changes.volumes.map((v) => ({
      id: `m:${v.service}:${v.name}`,
      kind: "volume" as const,
      mark: "+",
      owner: v.service,
      body: (
        <>
          volume {v.name} at {v.mount_path}
        </>
      ),
    })),
    ...changes.domains.map((d, i) => ({
      id: `d:${i}:${d.service}:${d.hostname ?? ""}`,
      kind: "domain" as const,
      mark: marks[d.action],
      owner: d.service,
      body: stagedDomain(d),
    })),
  ];
}

/** Staged changes as a list, one mono line each. */
export function StagedLines({ lines }: { lines: StagedLine[] }) {
  return (
    <ul className="font-mono text-xs leading-[1.9]">
      {lines.map((line) => (
        <li
          key={line.id}
          className="pl-[2ch] -indent-[2ch] wrap-break-word whitespace-pre-wrap"
        >
          <span className="text-warn">{line.mark}</span> {line.body}
          {line.note && <span className="text-mut"> {line.note}</span>}
        </li>
      ))}
    </ul>
  );
}
