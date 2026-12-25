import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { plural } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Page,
  Panel,
  SectionHead,
} from "../../ui/kit";
import { Field, Fields, Footer, useValidation } from "../create/form";
import { orgQueries } from "../org/data";
import { OrgSettingsBar } from "../org/SettingsBar";
import {
  type Group,
  grantPlace,
  useCreateGroup,
  useDeleteGroup,
  useGrantGroup,
  useGroupMember,
  useGroups,
  useRemoveGroupAgent,
  useRenameGroup,
  useRevokeGrant,
  useRoleName,
} from "./data";
import { GrantDialog } from "./GrantDialog";
import { ShadowNote } from "./ShadowNote";

// Settings › Groups (ADR 0080): the org's job functions. On the left the
// groups with who is in them and what they give; beside it the selected
// group's editor: its grants (a role at a place) and its members. Every
// action shows its `dock group` command.

export function GroupsPage({
  selected,
  onSelect,
}: {
  selected?: string;
  onSelect: (name: string | undefined) => void;
}) {
  const groups = useGroups();
  const create = useCreateGroup();
  const [adding, setAdding] = useState(false);
  useShortcuts([{ key: "n", label: "new group", run: () => setAdding(true) }]);
  const current = groups.find((g) => g.name === selected) ?? groups[0];
  return (
    <>
      <OrgSettingsBar
        actions={
          <Button primary onClick={() => setAdding(true)}>
            New group <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        <ShadowNote />
        <div className="@container">
          <div className="flex flex-col gap-8 @min-[600px]:flex-row">
            <section
              aria-label="Groups"
              className="min-w-0 @min-[600px]:w-[300px] @min-[600px]:shrink-0"
            >
              <Panel>
                <table>
                  <thead>
                    <tr>
                      <th className="pl-2.5!">Group</th>
                      <th className="pr-2.5! text-right">People</th>
                    </tr>
                  </thead>
                  <tbody>
                    {groups.map((g) => (
                      <tr
                        key={g.id}
                        className={`cursor-pointer ${g.id === current?.id ? "bg-sel [&>td]:bg-sel" : ""}`}
                        onClick={() => onSelect(g.name)}
                      >
                        <td className="py-2 pl-2.5! wrap-anywhere whitespace-normal">
                          <button
                            type="button"
                            aria-current={g.id === current?.id}
                            className="text-left aria-[current=true]:font-medium"
                            onClick={() => onSelect(g.name)}
                          >
                            {g.name}
                          </button>
                        </td>
                        <td className="py-2 pr-2.5! text-right text-mut tabular-nums">
                          {(g.members ?? []).length}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </Panel>
            </section>
            {current && (
              <GroupEditor
                key={current.id}
                group={current}
                onRenamed={onSelect}
              />
            )}
          </div>
        </div>
        {adding && (
          <NameDialog
            title="New group"
            submit="Create group"
            cli={(n) => `dock group create ${n}`}
            pending={create.isPending}
            error={create.error}
            onSave={(name) =>
              create.mutate(name, {
                onSuccess: (g) => {
                  setAdding(false);
                  onSelect(g.name);
                },
              })
            }
            onClose={() => {
              create.reset();
              setAdding(false);
            }}
          />
        )}
      </Page>
    </>
  );
}

function NameDialog({
  title,
  name = "",
  submit,
  cli,
  pending,
  error,
  onSave,
  onClose,
}: {
  title: string;
  name?: string;
  submit: string;
  cli: (name: string) => string;
  pending: boolean;
  error: Error | null;
  onSave: (name: string) => void;
  onClose: () => void;
}) {
  const [typed, setTyped] = useState(name);
  const next = typed.trim();
  const v = useValidation();
  const nameError = v.required(!next, "Enter a name, like Contractors.");
  return (
    <Dialog title={title} onClose={onClose}>
      <form
        ref={v.form}
        className="flex flex-col"
        onSubmit={(e) => {
          e.preventDefault();
          if (v.check(!!next)) onSave(next);
        }}
      >
        <Fields>
          <Field label="Name" error={nameError}>
            <input
              className={`field w-full ${nameError ? "border-fail" : ""}`}
              placeholder="Contractors"
              value={typed}
              aria-invalid={!!nameError}
              onChange={(e) => setTyped(e.target.value)}
            />
          </Field>
        </Fields>
        <Footer
          submit={submit}
          pending={pending}
          error={error}
          cli={[cli(next ? `"${next}"` : "<name>")]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

function GroupEditor({
  group,
  onRenamed,
}: {
  group: Group;
  onRenamed: (name: string | undefined) => void;
}) {
  const members = useSuspenseQuery(orgQueries.members()).data;
  const grant = useGrantGroup();
  const revoke = useRevokeGrant();
  const member = useGroupMember();
  const agent = useRemoveGroupAgent();
  const rename = useRenameGroup();
  const remove = useDeleteGroup();
  const roleName = useRoleName();
  const [open, setOpen] = useState<"rename" | "delete" | "grant">();
  const [adding, setAdding] = useState("");
  const people = (group.members ?? []).length;
  const tokens = (group.agents ?? []).length;
  const holders = people + tokens;
  const others = members.filter(
    (m) => !(group.members ?? []).some((g) => g.user_id === m.id),
  );
  return (
    <section
      aria-label={group.name}
      className="flex min-w-0 flex-1 flex-col gap-6"
    >
      <div className="flex items-center justify-between gap-2 border-b border-line pb-2">
        <h2 className="text-xl font-semibold wrap-anywhere">{group.name}</h2>
        <MoreMenu label={`More for ${group.name}`}>
          {(close) => (
            <>
              <MoreItem close={close} onClick={() => setOpen("rename")}>
                Rename…
              </MoreItem>
              <MoreSeparator />
              <MoreItem
                close={close}
                danger
                cli={`dock group delete "${group.name}"`}
                onClick={() => setOpen("delete")}
              >
                Remove group…
              </MoreItem>
            </>
          )}
        </MoreMenu>
      </div>
      {open === "rename" && (
        <NameDialog
          title={`Rename ${group.name}`}
          name={group.name}
          submit="Rename"
          cli={(n) => `dock group rename "${group.name}" ${n}`}
          pending={rename.isPending}
          error={rename.error}
          onSave={(name) => {
            if (name === group.name) return setOpen(undefined);
            rename.mutate(
              { group: group.name, name },
              {
                onSuccess: (g) => {
                  setOpen(undefined);
                  onRenamed(g.name);
                },
              },
            );
          }}
          onClose={() => {
            rename.reset();
            setOpen(undefined);
          }}
        />
      )}
      {open === "delete" && (
        <Confirm
          danger
          title={`Remove group ${group.name}?`}
          action="Remove group"
          cli={`dock group delete "${group.name}"`}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() =>
            remove.mutate(group.name, { onSuccess: () => onRenamed(undefined) })
          }
          onCancel={() => setOpen(undefined)}
        >
          {holders === 0
            ? "Nobody is in it."
            : `${[
                people > 0 && plural(people, "person", "people"),
                tokens > 0 && plural(tokens, "token"),
              ]
                .filter(Boolean)
                .join(
                  " and ",
                )} ${holders === 1 ? "loses" : "lose"} what it gives them right away.`}
        </Confirm>
      )}

      <section aria-labelledby="gives">
        <SectionHead
          id="gives"
          right={
            <Button small onClick={() => setOpen("grant")}>
              Give a role
            </Button>
          }
        >
          Roles it gives
        </SectionHead>
        {(group.grants ?? []).length === 0 ? (
          <p className="text-mut">
            None yet: people in it get nothing from it.
          </p>
        ) : (
          <Panel>
            <table>
              <thead>
                <tr>
                  <th>Role</th>
                  <th>On</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {(group.grants ?? []).map((g) => (
                  <tr key={g.id}>
                    <td className="py-2" title={g.role}>
                      {roleName(g.role)}
                    </td>
                    <td className="py-2">{grantPlace(g)}</td>
                    <td className="py-1.5 text-right">
                      <Act
                        small
                        cli={`dock group revoke ${g.id}`}
                        disabled={revoke.isPending}
                        onClick={() => revoke.mutate(g.id)}
                      >
                        Remove
                      </Act>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Panel>
        )}
        <ErrorText error={revoke.error} />
        {open === "grant" && (
          <GrantDialog
            title={`Give ${group.name} a role`}
            cli={`dock group grant "${group.name}"`}
            pending={grant.isPending}
            error={grant.error}
            onGrant={(g) =>
              grant.mutate(
                { group: group.name, grant: g },
                { onSuccess: () => setOpen(undefined) },
              )
            }
            onClose={() => {
              grant.reset();
              setOpen(undefined);
            }}
          />
        )}
      </section>

      <section aria-labelledby="group-people">
        <SectionHead
          id="group-people"
          right={
            others.length > 0 && (
              <form
                className="flex items-center gap-2"
                onSubmit={(e) => {
                  e.preventDefault();
                  if (!adding) return;
                  member.mutate(
                    { group: group.name, member: adding, add: true },
                    { onSuccess: () => setAdding("") },
                  );
                }}
              >
                <select
                  aria-label={`Add a member to ${group.name}`}
                  className="max-w-[200px]"
                  value={adding}
                  onChange={(e) => setAdding(e.target.value)}
                >
                  <option value="">Add a member</option>
                  {others.map((m) => (
                    <option key={m.id} value={m.email}>
                      {m.name ? `${m.name} (${m.email})` : m.email}
                    </option>
                  ))}
                </select>
                <Button
                  small
                  type="submit"
                  disabled={!adding || member.isPending}
                >
                  Add
                </Button>
              </form>
            )
          }
        >
          People
        </SectionHead>
        {(group.members ?? []).length === 0 &&
        (group.agents ?? []).length === 0 ? (
          <p className="text-mut">Nobody yet.</p>
        ) : (
          <ul className="panel flex flex-col">
            {(group.members ?? []).map((m) => (
              <li
                key={m.user_id}
                className="flex items-center justify-between gap-2 border-b border-line py-1.5"
              >
                <span>
                  {m.name} <span className="text-mut">{m.email}</span>
                </span>
                <Act
                  small
                  cli={`dock group remove "${group.name}" ${m.email}`}
                  disabled={member.isPending}
                  onClick={() =>
                    member.mutate({
                      group: group.name,
                      member: m.email,
                      add: false,
                    })
                  }
                >
                  Take out
                </Act>
              </li>
            ))}
          </ul>
        )}
        {(group.agents ?? []).length > 0 && (
          <ul className="flex flex-col">
            {(group.agents ?? []).map((ag) => (
              <li
                key={ag.token_id}
                className="flex items-center justify-between gap-2 border-b border-line py-1.5"
              >
                <span>
                  {ag.name} <span className="text-mut">token</span>
                </span>
                <Act
                  small
                  cli={`dock group remove "${group.name}" ${ag.name} --agent`}
                  disabled={agent.isPending}
                  onClick={() =>
                    agent.mutate({ group: group.name, token: ag.name })
                  }
                >
                  Take out
                </Act>
              </li>
            ))}
          </ul>
        )}
        <ErrorText error={member.error ?? agent.error} />
      </section>
    </section>
  );
}
