import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { queries, useProjects } from "../../data/queries";
import { Dialog } from "../../ui/Dialog";
import { Check } from "../../ui/kit";
import { Field, Fields, Footer, Group } from "../create/form";
import {
  type GrantRequest,
  grantFlags,
  useCustomRoles,
  useRoles,
} from "./data";

// A role at a place (ADR 0080): a built-in role, the org or a project or

const kindsList = ["production", "other", "previews"] as const;
type Kind = (typeof kindsList)[number];
const lifetimes: [number, string][] = [
  [0, "never"],
  [4, "in 4 hours"],
  [24, "in 1 day"],
  [168, "in 7 days"],
  [720, "in 30 days"],
];

/**
 * Gives a role somewhere, for a while or for good. onGrant runs the
 * mutation; the caller closes the dialog once it went through.
 */
export function GrantDialog({
  title,
  cli,
  pending,
  error,
  onGrant,
  only,
  children,
  blocked = false,
  onClose,
}: {
  title: string;
  /** The CLI command before the role and flags. */
  cli: string;
  pending: boolean;
  error: Error | null;
  onGrant: (g: GrantRequest) => void;
  /**
   * Offer only these built-in roles (by key) and the org's own roles that
   * hold a permission starting with perms ("data."); every role without.
   */
  only?: { roles: readonly string[]; perms: string };
  /** Fields before the role: who gets it, where the title doesn't say. */
  children?: ReactNode;
  /** Those fields aren't filled in yet. */
  blocked?: boolean;
  onClose: () => void;
}) {
  const allRoles = useRoles();
  const allOwn = useCustomRoles();
  const roles = only
    ? allRoles.filter((r) => only.roles.includes(r.key))
    : allRoles;
  const own = only
    ? allOwn.filter((r) =>
        (r.holds ?? []).some((p) => p.startsWith(only.perms)),
      )
    : allOwn;
  const projects = useProjects();
  const [chosen, setRole] = useState("");
  const offered = new Set([
    ...own.map((r) => r.name),
    ...roles.flatMap((r) => (r.levels ?? []).map((l) => l.role)),
  ]);
  const role = offered.has(chosen) ? chosen : "";
  const [project, setProject] = useState("");
  const [environment, setEnvironment] = useState("");
  const [kinds, setKinds] = useState<Kind[]>([]);
  const [hours, setHours] = useState(0);
  const envs =
    useQuery({
      ...queries.overview(project),
      enabled: project !== "",
      select: (o) => o.environments,
    }).data ?? [];
  const grant: GrantRequest = {
    role,
    project: project || undefined,
    environment: environment || undefined,
    kinds:
      environment || kinds.length === 3
        ? undefined
        : kinds.length
          ? kinds
          : undefined,
    for_hours: hours || undefined,
  };
  const place = project ? (environment ? "" : ` in ${project}`) : "";
  return (
    <Dialog title={title} onClose={onClose}>
      <form
        className="flex flex-col"
        onSubmit={(e) => {
          e.preventDefault();
          if (role && !blocked) onGrant(grant);
        }}
      >
        <Fields>
          {children}
          <Field label="Role">
            <select
              className="field w-full"
              value={role}
              onChange={(e) => setRole(e.target.value)}
            >
              <option value="">Pick a role</option>
              {own.length > 0 && (
                <optgroup label="Custom roles">
                  {own.map((r) => (
                    <option
                      key={r.id}
                      value={r.name}
                      title={(r.holds ?? []).join(" ")}
                    >
                      {r.name}
                    </option>
                  ))}
                </optgroup>
              )}
              {roles.map((r) => (
                <optgroup key={r.key} label={r.name}>
                  {(r.levels ?? []).map((l) => (
                    <option
                      key={l.role}
                      value={l.role}
                      title={(l.permissions ?? []).join(" ")}
                    >
                      {r.name}
                      {l.name ? ` ${l.name}` : ""}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
          </Field>
          <Field label="On">
            <select
              className="field w-full"
              value={project}
              onChange={(e) => {
                setProject(e.target.value);
                setEnvironment("");
              }}
            >
              <option value="">the whole organization</option>
              {projects.map((p) => (
                <option key={p.name} value={p.name}>
                  {p.name}
                </option>
              ))}
            </select>
          </Field>
          {project && (
            <Field label="Environment">
              <select
                className="field w-full"
                value={environment}
                onChange={(e) => setEnvironment(e.target.value)}
              >
                <option value="">every environment</option>
                {envs.map(({ environment: e }) => (
                  <option key={e.name} value={e.name}>
                    {e.name}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {!environment && (
            <Group
              label="Only in"
              note={
                kinds.length === 0
                  ? `None picked: every environment${place}.`
                  : undefined
              }
            >
              {kindsList.map((k) => (
                <Check
                  key={k}
                  label={k}
                  checked={kinds.includes(k)}
                  onChange={(on) =>
                    setKinds(on ? [...kinds, k] : kinds.filter((x) => x !== k))
                  }
                />
              ))}
            </Group>
          )}
          <Field label="Ends">
            <select
              className="field w-full"
              value={hours}
              onChange={(e) => setHours(Number(e.target.value))}
            >
              {lifetimes.map(([h, label]) => (
                <option key={h} value={h}>
                  {label}
                </option>
              ))}
            </select>
          </Field>
        </Fields>
        <Footer
          submit="Give role"
          pending={pending}
          disabled={!role || blocked}
          reason={blocked ? "Pick who first." : "Pick a role first."}
          error={error}
          cli={[
            `${cli} ${role.includes(" ") ? `"${role}"` : role || "<role>"} ${grantFlags(grant)}`.trim(),
          ]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
