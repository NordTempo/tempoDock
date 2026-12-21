import { useState } from "react";
import { useShortcuts } from "../../shell/keys";
import { plural } from "../../ui/format";
import {
  Act,
  Button,
  Check,
  Confirm,
  ErrorText,
  Page,
  Panel,
  SectionHead,
} from "../../ui/kit";
import { useValidation } from "../create/form";
import { OrgSettingsBar } from "../org/SettingsBar";
import {
  type AreaRole,
  type Role,
  useCustomRoles,
  useDeleteRole,
  useRoles,
  useSaveRole,
} from "./data";
import { ShadowNote } from "./ShadowNote";

// Settings › Roles (ADR 0080): the built-in area roles, the same in every
// org, and the org's own: built-in roles and single permissions under a
// name ("Release manager"), granted like a built-in one. Selecting one of
// the org's opens its editor beside the list; "new" makes one.

export function RolesPage({
  selected,
  onSelect,
}: {
  selected?: string;
  onSelect: (name: string | undefined) => void;
}) {
  const builtIn = useRoles();
  const own = useCustomRoles();
  const current = own.find((r) => r.name === selected);
  useShortcuts([{ key: "n", label: "new role", run: () => onSelect("new") }]);
  return (
    <>
      <OrgSettingsBar
        actions={
          <Button primary={!selected} onClick={() => onSelect("new")}>
            New role <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        <ShadowNote />
        <div className="flex flex-col gap-8 lg:flex-row">
          <div
            className={`flex min-w-0 flex-col gap-6 lg:w-[400px] lg:shrink-0 ${current || selected === "new" ? "max-lg:hidden" : ""}`}
          >
            <section aria-labelledby="custom-roles">
              <SectionHead id="custom-roles">Custom</SectionHead>
              {own.length === 0 ? (
                <p className="text-mut">
                  None yet. A custom role puts several of the built-in ones
                  under one name, like Release manager.
                </p>
              ) : (
                <Panel>
                  <table>
                    <thead>
                      <tr>
                        <th className="pl-2.5!">Role</th>
                        <th>Held by</th>
                      </tr>
                    </thead>
                    <tbody>
                      {own.map((r) => (
                        <tr
                          key={r.id}
                          className={`cursor-pointer ${r.name === selected ? "bg-sel [&>td]:bg-sel" : ""}`}
                          onClick={() => onSelect(r.name)}
                        >
                          <td className="py-2 pl-2.5!">
                            <button
                              type="button"
                              className="text-left"
                              onClick={() => onSelect(r.name)}
                            >
                              {r.name}
                            </button>
                          </td>
                          <td className="py-2 whitespace-normal text-mut">
                            {heldBy(r)}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </Panel>
              )}
            </section>
            <section aria-labelledby="built-in">
              <SectionHead id="built-in">Built in</SectionHead>
              <Panel>
                <table>
                  <thead>
                    <tr>
                      <th>Role</th>
                      <th>Levels</th>
                    </tr>
                  </thead>
                  <tbody>
                    {builtIn.map((r) => (
                      <tr key={r.key}>
                        <td className="py-1.5">{r.name}</td>
                        <td className="py-1.5 whitespace-normal text-mut">
                          {(r.levels ?? [])
                            .map((l) => l.name)
                            .filter(Boolean)
                            .join(" · ") || "no levels: has it or not"}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Panel>
            </section>
          </div>
          {(current || selected === "new") && (
            <RoleEditor
              key={current?.id ?? "new"}
              role={current}
              builtIn={builtIn}
              onDone={onSelect}
            />
          )}
        </div>
      </Page>
    </>
  );
}

const heldBy = (r: Role) =>
  [...(r.groups ?? []), ...(r.people ?? [])].join(", ") || "nobody";

const levelIn = (r: AreaRole, includes: string[]) =>
  (r.levels ?? []).find((l) => includes.includes(l.role))?.role ?? "";

function RoleEditor({
  role,
  builtIn,
  onDone,
}: {
  role?: Role;
  builtIn: AreaRole[];
  onDone: (name: string | undefined) => void;
}) {
  const save = useSaveRole();
  const remove = useDeleteRole();
  const [name, setName] = useState(role?.name ?? "");
  const [description, setDescription] = useState(role?.description ?? "");
  const [includes, setIncludes] = useState<string[]>(role?.includes ?? []);
  const [perms, setPerms] = useState<string[]>(role?.permissions ?? []);
  const [asking, setAsking] = useState(false);
  const v = useValidation();
  const nameError = v.required(!name.trim(), "Enter a name.");
  const areas = builtIn.filter((r) => r.key !== "full");
  const included = new Set(
    areas.flatMap(
      (r) =>
        (r.levels ?? []).find((l) => includes.includes(l.role))?.permissions ??
        [],
    ),
  );
  const holds = new Set([...included, ...perms]);
  const flags = [
    includes.length > 0 && `--include ${includes.join(",")}`,
    perms.length > 0 && `--permission ${perms.join(",")}`,
  ]
    .filter(Boolean)
    .join(" ");
  const cli = role
    ? `dock role edit "${role.name}"${name.trim() !== role.name ? ` --name "${name.trim()}"` : ""} ${flags}`
    : `dock role create "${name.trim() || "<name>"}" ${flags}`;
  return (
    <section
      aria-label={role?.name ?? "New role"}
      className="flex min-w-0 flex-1 flex-col gap-4"
    >
      <form
        ref={v.form}
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!name.trim() && holds.size > 0)) return;
          save.mutate(
            {
              was: role?.name,
              role: {
                name: name.trim(),
                description,
                includes,
                permissions: perms,
              },
            },
            { onSuccess: (r) => onDone(r.name) },
          );
        }}
      >
        <div className="sticky top-[calc(var(--shell-top)+64px)] z-[5] flex flex-wrap items-center gap-2 border-b border-line bg-page py-2">
          <h2 className="mr-auto text-xl font-semibold wrap-anywhere">
            {role?.name ?? "New role"}
          </h2>
          {role && (
            <Act
              danger
              cli={`dock role delete "${role.name}"`}
              onClick={() => setAsking(true)}
            >
              Remove
            </Act>
          )}
          <Button onClick={() => onDone(undefined)}>
            {role ? "Close" : "Cancel"}
          </Button>
          <Act primary type="submit" cli={cli.trim()} disabled={save.isPending}>
            {role ? "Save role" : "Create role"}
          </Act>
        </div>
        <ErrorText error={save.error} />
        {v.tried && holds.size === 0 && (
          <p role="alert" className="text-fail">
            Pick at least one role or permission it gives.
          </p>
        )}
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="flex flex-col gap-1.5">
            <span className="text-xs text-faint">Name</span>
            <input
              className={`field ${nameError ? "border-fail" : ""}`}
              placeholder="Release manager"
              value={name}
              aria-invalid={!!nameError}
              onChange={(e) => setName(e.target.value)}
            />
            {nameError && (
              <span role="alert" className="text-xs text-fail">
                {nameError}
              </span>
            )}
          </label>
          <label className="flex flex-col gap-1.5">
            <span className="text-xs text-faint">What it is for</span>
            <input
              className="field"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </label>
        </div>

        <h3 className="font-semibold">Built-in roles it includes</h3>
        <div className="grid grid-cols-[repeat(auto-fill,minmax(220px,1fr))] gap-x-4 gap-y-2">
          {areas.map((r) => (
            <label
              key={r.key}
              className="flex items-center justify-between gap-2"
            >
              <span>{r.name}</span>
              <select
                className="field"
                value={levelIn(r, includes)}
                onChange={(e) => {
                  const keep = includes.filter(
                    (x) => !(r.levels ?? []).some((l) => l.role === x),
                  );
                  setIncludes(
                    e.target.value ? [...keep, e.target.value] : keep,
                  );
                }}
              >
                <option value="">none</option>
                {(r.levels ?? []).map((l) => (
                  <option key={l.role} value={l.role}>
                    {l.name || "yes"}
                  </option>
                ))}
              </select>
            </label>
          ))}
        </div>

        <h3 className="font-semibold">Extra permissions</h3>
        <div className="grid grid-cols-[repeat(auto-fill,minmax(220px,1fr))] gap-x-4 gap-y-1 font-mono text-xs">
          {[
            ...new Set(
              areas.flatMap((r) => r.levels?.at(-1)?.permissions ?? []),
            ),
          ].map((p) => (
            <Check
              key={p}
              label={p}
              checked={included.has(p) || perms.includes(p)}
              disabled={included.has(p)}
              onChange={(on) =>
                setPerms(on ? [...perms, p] : perms.filter((x) => x !== p))
              }
            />
          ))}
        </div>
        <p className="text-mut">
          {plural(holds.size, "permission")} in all.
          {role && ` Held by ${heldBy(role)}, from their next request.`}
        </p>
      </form>
      {asking && role && (
        <Confirm
          danger
          title={`Remove role ${role.name}?`}
          action="Remove role"
          cli={`dock role delete "${role.name}"`}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() =>
            remove.mutate(role.name, { onSuccess: () => onDone(undefined) })
          }
          onCancel={() => {
            remove.reset();
            setAsking(false);
          }}
        >
          Held by {heldBy(role)}: they lose what it gives them right away.
        </Confirm>
      )}
    </section>
  );
}
