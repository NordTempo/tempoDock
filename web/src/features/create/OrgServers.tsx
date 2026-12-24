import { useState } from "react";
import type { components } from "../../api/schema";
import { useServersIfOperator } from "../../data/queries";
import { Button } from "../../ui/kit";
import type { RunsOn } from "../org/data";
import { previews, RunsOnPicker, ServerTicks, setCli } from "../org/RunsOn";
import {
  input,
  invalid,
  nameProblem,
  toName,
  type useValidation,
} from "./form";

type Row = { key: number; name: string; fixed?: boolean } & RunsOn;

const any: RunsOn = { any_server: true, servers: [] };

/**
 * The environments a new organization starts with and the servers they
 * run on, for operators with more than one server open to every
 * organization; for everyone else `show` is false and it starts with
 * production and PR previews on any server.
 *
 *   const v = useValidation();
 *   const envs = useNewOrgEnvironments(v);
 *   {envs.show && <NewOrgEnvironments {...envs} />}
 *   create.mutate({ slug, environments: envs.request });
 */
export function useNewOrgEnvironments({
  required,
}: Pick<ReturnType<typeof useValidation>, "required">) {
  const servers = useServersIfOperator().filter(
    (s) => s.all_orgs && s.status !== "revoked",
  );
  const [rows, setRows] = useState<Row[]>([
    { key: 0, name: "production", fixed: true, ...any },
    { key: 1, name: previews, fixed: true, ...any },
  ]);
  const problem = (row: Row) =>
    row.fixed
      ? undefined
      : row.name && rows.some((r) => r.key < row.key && r.name === row.name)
        ? `${row.name} is already in the list.`
        : (nameProblem("environment", row.name) ??
          required(!row.name, "Enter a name, or remove it."));
  const chosen = rows.filter((r) => !r.fixed || !r.any_server);
  const request: components["schemas"]["NewOrgEnvironment"][] = chosen.map(
    ({ name, any_server, servers }) =>
      any_server ? { name, any_server } : { name, servers },
  );
  return {
    show: servers.length > 1 || chosen.length > 0,
    servers,
    rows,
    setRows,
    problem,
    request,
    wrong: rows.some((r) => !r.name || problem(r)),
    /** The commands that do the same once the organization exists. */
    cli: (org: string) =>
      chosen.map((r) => `${setCli(r.name, r)} --org ${org}`),
  };
}

/** The rows useNewOrgEnvironments holds, for a dialog under its Fields. */
export function NewOrgEnvironments({
  servers,
  rows,
  setRows,
  problem,
}: Pick<
  ReturnType<typeof useNewOrgEnvironments>,
  "servers" | "rows" | "setRows" | "problem"
>) {
  const change = (key: number, to: Partial<Row>) =>
    setRows(rows.map((r) => (r.key === key ? { ...r, ...to } : r)));
  return (
    <table className="mt-3">
      <thead>
        <tr>
          <th>Environment</th>
          <th>Runs on</th>
          <th />
        </tr>
      </thead>
      <tbody>
        {rows.map((row) => {
          const wrong = problem(row);
          const what = row.name === previews ? "PR previews" : row.name;
          return (
            <tr key={row.key}>
              <td className="py-1.5 align-top whitespace-normal">
                {row.fixed ? (
                  <span
                    className={`inline-block py-1 ${row.name === previews ? "" : "font-mono"}`}
                  >
                    {what}
                  </span>
                ) : (
                  <>
                    <input
                      aria-label="Environment name"
                      placeholder="staging"
                      value={row.name}
                      onChange={(e) =>
                        change(row.key, { name: toName(e.target.value) })
                      }
                      spellCheck={false}
                      autoComplete="off"
                      aria-invalid={!!wrong}
                      className={`${input} w-full ${invalid(wrong)}`}
                    />
                    {wrong && (
                      <span role="alert" className="text-xs text-fail">
                        {wrong}
                      </span>
                    )}
                  </>
                )}
              </td>
              <td className="py-1.5 align-top whitespace-normal">
                <RunsOnPicker
                  what={what || "new environment"}
                  value={row}
                  onChange={(to) => change(row.key, to)}
                >
                  {(ticks) => (
                    <ServerTicks
                      {...ticks}
                      servers={servers
                        .filter((s) =>
                          row.name === "production"
                            ? s.accepts_production
                            : s.accepts_non_production,
                        )
                        .map((s) => ({
                          name: s.name,
                          online: s.status === "online",
                        }))}
                    />
                  )}
                </RunsOnPicker>
              </td>
              <td className="py-1.5 text-right align-top">
                {!row.fixed && (
                  <Button
                    small
                    aria-label={`Remove ${what || "the new environment"}`}
                    onClick={() =>
                      setRows(rows.filter((r) => r.key !== row.key))
                    }
                  >
                    Remove
                  </Button>
                )}
              </td>
            </tr>
          );
        })}
        <tr>
          <td colSpan={3} className="py-1.5">
            <Button
              small
              onClick={() =>
                setRows([
                  ...rows,
                  { key: (rows.at(-1)?.key ?? 1) + 1, name: "", ...any },
                ])
              }
            >
              Add environment
            </Button>
          </td>
        </tr>
      </tbody>
    </table>
  );
}
