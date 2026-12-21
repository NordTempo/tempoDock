import { useState } from "react";
import type { components } from "../../api/schema";
import { plural } from "../../ui/format";
import { Act, Button, ErrorText } from "../../ui/kit";
import { Choice } from "../create/form";
import { useRoles } from "./data";

// What agents may use (ADR 0080, phase 6), as a matrix: a person's agent

type Setting = components["schemas"]["AgentSetting"];
const kinds = ["production", "other", "previews"] as const;
type Kind = (typeof kinds)[number];
const kindLabel: Record<Kind, string> = {
  production: "Production",
  other: "Other environments",
  previews: "Previews",
};

/**
 * The editable matrix: an area role per row, an environment kind per
 * column, each a level (off, its own, all) and, for areas whose changes
 * can ask first (the role's asks), ask. On a phone one kind shows at a
 * time. Save, in a bar that stays in view while something changed, sends
 * the changed cells; cli is each one's command. onDiscard clears a failed
 * save's error.
 */
export function AgentMatrix({
  saved,
  pending,
  error,
  cli: cliOf,
  onSave,
  onDiscard,
}: {
  saved: Setting[];
  pending: boolean;
  error: Error | null;
  cli: (c: Setting) => string;
  onSave: (changed: Setting[]) => void;
  onDiscard: () => void;
}) {
  const roles = useRoles();
  const [cells, setCells] = useState<Setting[]>(saved);
  const [kind, setKind] = useState<Kind>("production");
  const levelsOf = (area: string) => {
    const r = roles.find((x) => x.key === area);
    return (r?.levels ?? []).map((l) => l.name || "yes").filter(Boolean);
  };
  const changed = cells.filter((c, i) => {
    const s = saved[i];
    return s && (s.level !== c.level || !!s.ask !== !!c.ask);
  });
  const cli = changed.map(cliOf).join("; ");
  const update = (i: number, patch: Partial<Setting>) =>
    setCells(cells.map((c, j) => (j === i ? { ...c, ...patch } : c)));
  const areas = [...new Set(cells.map((c) => c.area))];
  const asks = (area: string) => !!roles.find((r) => r.key === area)?.asks;
  return (
    <div className="flex flex-col">
      <div className="mb-2 sm:hidden">
        <Choice
          label="Environments"
          name="agent-kind"
          value={kind}
          options={kinds.map((k) => [k, k] as const)}
          onChange={setKind}
        />
      </div>
      <table className="border-t border-line">
        <thead>
          <tr>
            <th>Area</th>
            {kinds.map((k) => (
              <th key={k} className={k === kind ? "" : "max-sm:hidden"}>
                {kindLabel[k]}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {areas.map((area) => (
            <tr key={area}>
              <td className="py-1.5">
                {roles.find((r) => r.key === area)?.name ?? area}
              </td>
              {kinds.map((k) => {
                const i = cells.findIndex(
                  (c) => c.area === area && c.kind === k,
                );
                const c = cells[i];
                const hidden = k === kind ? "" : "max-sm:hidden";
                if (!c) return <td key={k} className={hidden} />;
                return (
                  <td key={k} className={`py-1.5 ${hidden}`}>
                    <span className="flex items-center gap-2">
                      <select
                        className="field w-28"
                        aria-label={`${area} in ${k}`}
                        value={c.level}
                        onChange={(e) => update(i, { level: e.target.value })}
                      >
                        <option value="off">off</option>
                        {levelsOf(area).map((l) => (
                          <option key={l} value={l === "yes" ? "" : l}>
                            {l}
                          </option>
                        ))}
                        <option value="all">all</option>
                      </select>
                      {asks(area) && (
                        <label className="flex items-center gap-1 text-mut">
                          <input
                            type="checkbox"
                            className="accent-fg"
                            checked={!!c.ask}
                            onChange={(e) =>
                              update(i, { ask: e.target.checked })
                            }
                          />
                          ask
                        </label>
                      )}
                    </span>
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>
      {(changed.length > 0 || error) && (
        <div className="sticky bottom-0 flex flex-wrap items-center gap-2 border-t border-line bg-page py-3">
          <span className="text-warn-text">
            {plural(changed.length, "change")} not saved
          </span>
          <ErrorText error={error} />
          <span className="ml-auto flex gap-2">
            <Button
              disabled={pending}
              onClick={() => {
                setCells(saved);
                onDiscard();
              }}
            >
              Discard
            </Button>
            <Act
              primary
              cli={cli}
              disabled={pending || changed.length === 0}
              onClick={() => onSave(changed)}
            >
              Save
            </Act>
          </span>
        </div>
      )}
    </div>
  );
}
