import { useSuspenseQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, Suspense, useState } from "react";
import type { components } from "../../api/schema";
import { useIsAdmin, useSession } from "../../data/queries";
import type { Scope, User } from "../../data/types";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import { ago, day, plural } from "../../ui/format";
import {
  Button,
  Confirm,
  ErrorText,
  Long,
  Menu,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  menuItem,
  Page,
  Panel,
  StateText,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import { useGroupMember, useGroups } from "../access/data";
import { PersonAccess } from "../access/PersonAccess";
import { ShadowNote } from "../access/ShadowNote";
import { Footer, Saved, useValidation } from "../create/form";
import {
  orgQueries,
  roleNote,
  useCreateInvite,
  useOrgName,
  useRemoveMember,
  useRenewInvite,
  useRevokeInvite,
  useSetMemberRole,
} from "./data";
import {
  InviteLink,
  type InviteLinkInfo,
  LocalLinkNote,
  linkInfo,
  useInviteBase,
} from "./inviteLink";
import { Avatar, PersonCell, TwoFactorState } from "./people";
import { OrgSettingsBar } from "./SettingsBar";

type Invite = components["schemas"]["Invite"];

const roles: Scope[] = ["read", "deploy", "admin"];

/**
 * The organization's members and open invites (`dock org members`,
 * `dock org invite`), with what each role may do beside them. Admins
 * only: the API refuses everyone else, so others are told whom to ask.
 */
export function MembersPage() {
  const org = useOrgName();
  if (!useIsAdmin()) {
    return (
      <>
        <OrgSettingsBar />
        <Page>
          <p className="text-mut">
            Ask an admin of {org} to invite people or change roles.
          </p>
        </Page>
      </>
    );
  }
  return <Members />;
}

function Members() {
  const members = useSuspenseQuery(orgQueries.members()).data;
  const required = useSuspenseQuery(orgQueries.org()).data.require_two_factor;
  const without = members.filter((u) => !u.two_factor).length;
  const invites = useSuspenseQuery(orgQueries.invites()).data;
  const me = useSession();
  const slug = useOrg();
  const [inviting, setInviting] = useState(false);
  const [link, setLink] = useState<InviteLinkInfo>();
  const groups = useGroups();
  // Under enforce groups decide; a role is only their summary (ADR 0080).
  const enforce = me?.access_model === "enforce";
  const [person, setPerson] = useState<string>();
  const groupsOf = (id: number) =>
    groups
      .filter((g) => (g.members ?? []).some((m) => m.user_id === id))
      .map((g) => g.name);
  const invite = useInviteBase(inviting || !!link);
  useShortcuts([
    { key: "n", label: "invite people", run: () => setInviting(true) },
  ]);
  return (
    <>
      <OrgSettingsBar
        actions={
          <>
            <Button primary onClick={() => setInviting(true)}>
              Invite people <kbd>N</kbd>
            </Button>
            <MoreMenu>
              {(close) => (
                <MoreItem
                  close={close}
                  onClick={async () => {
                    await navigator.clipboard.writeText(
                      cliLines(enforce).join("\n"),
                    );
                    notify("Copied the dock commands for members");
                  }}
                >
                  Copy CLI commands
                </MoreItem>
              )}
            </MoreMenu>
          </>
        }
      />
      <Page>
        <div className="@container">
          <div
            className={`grid items-start gap-8 ${enforce ? "" : "@min-[1240px]:grid-cols-[minmax(0,1fr)_320px]"}`}
          >
            <div className="flex min-w-0 flex-col gap-5">
              <ShadowNote />
              {without > 0 && (
                <p className="text-warn-text">
                  {plural(without, "person", "people")} without two-factor
                  sign-in.{" "}
                  <Link
                    to="/$org/settings/general"
                    params={{ org: slug }}
                    className="text-warn underline"
                  >
                    {required
                      ? "They can't act here until they add one"
                      : "Require it in General"}
                  </Link>
                </p>
              )}
              {inviting && (
                <InviteDialog
                  note={
                    invite.local && <LocalLinkNote operator={invite.operator} />
                  }
                  onCreated={(created) => {
                    setInviting(false);
                    setLink(created);
                  }}
                  onCancel={() => setInviting(false)}
                />
              )}
              {link && (
                <InviteLink
                  link={link}
                  live={invites.find((i) => i.id === link.id)?.mail}
                  url={`${invite.base}/invite/${link.code}`}
                  note={
                    invite.local && <LocalLinkNote operator={invite.operator} />
                  }
                  onDone={() => setLink(undefined)}
                />
              )}
              <Panel className="@container">
                <table>
                  <thead>
                    <tr>
                      <th>Person</th>
                      {!enforce && <th>Role</th>}
                      <th className="@max-[760px]:hidden">Groups</th>
                      <th
                        className="@max-[760px]:hidden"
                        title="Whether they sign in with a second factor"
                      >
                        Two-factor
                      </th>
                      <th className="@max-[900px]:hidden">Signed in with</th>
                      <th className="@max-[900px]:hidden">Added</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {members.map((u) => (
                      <MemberRow
                        key={u.id}
                        member={u}
                        required={required}
                        you={me?.email === u.email}
                        groups={groupsOf(u.id)}
                        allGroups={groups.map((g) => g.name)}
                        enforce={enforce}
                        onOpen={() => setPerson(u.email)}
                      />
                    ))}
                    {invites.map((i) => (
                      <InviteRow
                        key={`invite-${i.id}`}
                        invite={i}
                        enforce={enforce}
                        onLink={setLink}
                      />
                    ))}
                  </tbody>
                </table>
              </Panel>
            </div>
            {/* Roles only decide until the model enforces (ADR 0080). */}
            {!enforce && <Roles />}
          </div>
          {person && (
            <Suspense fallback={null}>
              <PersonAccess
                email={person}
                onClose={() => setPerson(undefined)}
              />
            </Suspense>
          )}
        </div>
      </Page>
    </>
  );
}

/**
 * The `dock` commands for this page, one a line, for the header menu's
 * "Copy CLI commands": under enforce groups decide, so there is no role
 * command (ADR 0080).
 */
const cliLines = (enforce: boolean) =>
  enforce
    ? [
        "dock group add|remove <group> <email>",
        "dock can <email>",
        "dock org member remove <email>",
      ]
    : [
        "dock org member role <email> read|deploy|admin",
        "dock group add|remove <group> <email>",
        "dock can <email>",
        "dock org member remove <email>",
      ];

function Roles() {
  return (
    <aside
      aria-labelledby="roles"
      className="flex max-w-[640px] min-w-0 flex-col gap-3"
    >
      <h2 id="roles" className="font-semibold">
        What each role can do
      </h2>
      <dl className="panel">
        {roles.map((r) => (
          <div
            key={r}
            className="border-b border-soft px-3.5 py-3 last:border-b-0"
          >
            <dt className="font-medium">{r}</dt>
            <dd className="text-xs text-mut">{roleNote[r]}</dd>
          </div>
        ))}
      </dl>
    </aside>
  );
}

function InviteDialog({
  note,
  onCreated,
  onCancel,
}: {
  /** Why the link may not open for them, when it may not. */
  note: ReactNode;
  onCreated: (link: InviteLinkInfo) => void;
  onCancel: () => void;
}) {
  const create = useCreateInvite();
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<Scope>();
  const v = useValidation();
  const typed = email.trim();
  const validEmail = /^[^\s@]+@[^\s@]+$/.test(typed);
  const emailError =
    v.required(!typed, "Enter their email address.") ??
    v.required(
      !!typed && !validEmail,
      "Enter an email address, like name@company.com.",
    );
  const roleError = v.required(
    !role,
    "Pick a role: it decides what they can do here.",
  );
  return (
    <Dialog title="Invite someone" wide onClose={onCancel}>
      <form
        ref={v.form}
        noValidate
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(validEmail && !!role) || !role) return;
          create.mutate(
            { email: typed, role },
            {
              onSuccess: (c) => onCreated(linkInfo(c)),
            },
          );
        }}
      >
        <label className="flex flex-col gap-1">
          <span className="text-xs text-sec">Email</span>
          <input
            type="email"
            placeholder="name@company.com"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            aria-invalid={!!emailError}
            aria-describedby={emailError ? "invite-email-error" : undefined}
            className={`field ${emailError ? "border-fail" : ""}`}
          />
          {emailError && (
            <span
              id="invite-email-error"
              role="alert"
              className="text-xs text-fail"
            >
              {emailError}
            </span>
          )}
        </label>
        <fieldset
          className="flex flex-col"
          aria-describedby={roleError ? "invite-role-error" : undefined}
        >
          <legend className="mb-1 text-xs text-sec">Role</legend>
          {roles.map((r) => (
            <label key={r} className="flex min-h-[24px] items-baseline gap-2">
              <input
                type="radio"
                name="invite-role"
                className="translate-y-[3px] accent-fg"
                value={r}
                checked={role === r}
                onChange={() => setRole(r)}
                aria-invalid={!!roleError}
              />
              <span className="w-14 flex-none font-medium">{r}</span>
              <span className="text-xs text-mut">{roleNote[r]}</span>
            </label>
          ))}
          {roleError && (
            <span
              id="invite-role-error"
              role="alert"
              className="text-xs text-fail"
            >
              {roleError}
            </span>
          )}
        </fieldset>
        {/* Before they press it, not after: whether a mail goes out depends
          on the platform's email (ADR 0079), which members can't see. */}
        <p className="text-xs text-mut">
          You get a link to copy, also emailed to them when this Dock sends
          email. It works once, for this address.
        </p>
        {note}
        <Footer
          className="mt-0"
          submit="Create invite link"
          pending={create.isPending}
          problem={v.problem(
            [!typed && "an email", !role && "a role"],
            !validEmail,
          )}
          error={create.error}
          cli={[
            `dock org invite ${typed || "<email>"} --role ${role ?? "<role>"}`,
          ]}
          onClose={onCancel}
        />
      </form>
    </Dialog>
  );
}

function RoleSelect({
  id,
  value,
  onChange,
  label,
  disabled,
}: {
  id?: string;
  value: Scope;
  onChange: (role: Scope) => void;
  label?: string;
  disabled?: boolean;
}) {
  return (
    <select
      id={id}
      aria-label={label}
      value={value}
      disabled={disabled}
      onChange={(e) =>
        onChange(roles.find((r) => r === e.target.value) ?? value)
      }
    >
      {roles.map((r) => (
        <option key={r}>{r}</option>
      ))}
    </select>
  );
}

const signedIn = (u: User) =>
  [
    u.sessions > 0 && plural(u.sessions, "session"),
    u.tokens > 0 && plural(u.tokens, "token"),
  ]
    .filter(Boolean)
    .join(", ");

function MemberRow({
  member,
  required,
  you,
  groups,
  allGroups,
  enforce,
  onOpen,
}: {
  member: User;
  /** The org requires a second factor (ADR 0057): those without can't act here. */
  required: boolean;
  you: boolean;
  /** The groups they are in, and the org's (ADR 0080). */
  groups: string[];
  allGroups: string[];
  /** Groups decide: no role to set, only groups (ADR 0080). */
  enforce: boolean;
  /** Shows what they can do, and the roles given to them alone. */
  onOpen: () => void;
}) {
  const { id, email, name, role } = member;
  const setRole = useSetMemberRole();
  const membership = useGroupMember();
  const remove = useRemoveMember();
  const [asking, setAsking] = useState(false);
  const access = signedIn(member);
  const groupsField = (
    <GroupsField
      email={email}
      groups={groups}
      allGroups={allGroups}
      pending={membership.isPending}
      onToggle={(group, add) =>
        membership.mutate({ group, member: email, add })
      }
    />
  );
  return (
    <tr className="*:align-middle">
      <td className="py-2 @max-[760px]:w-full">
        <button
          type="button"
          className="text-left hover:underline"
          title="What they can do"
          onClick={onOpen}
        >
          <PersonCell name={name} email={email} you={you} />
        </button>
        <span className="mt-1 flex flex-wrap items-center gap-2 pl-[31px] text-xs @min-[760px]:hidden">
          {groupsField}
          {!member.two_factor && (
            <span className={required ? "text-warn" : "text-mut"}>
              no two-factor
            </span>
          )}
          <ErrorText error={membership.error} />
        </span>
      </td>
      {!enforce && (
        <td className="py-1.5">
          {you ? (
            <span className="px-[9px]">{role}</span>
          ) : (
            <>
              <RoleSelect
                label={`Role of ${email}`}
                value={role}
                disabled={setRole.isPending}
                onChange={(r) => setRole.mutate({ id, role: r })}
              />
              {setRole.isSuccess && (
                <div>
                  <Saved ok />
                </div>
              )}
              <ErrorText error={setRole.error} />
            </>
          )}
        </td>
      )}
      <td className="min-w-[150px] py-1.5 @max-[760px]:hidden @min-[1000px]:min-w-[240px]">
        {groupsField}
        <ErrorText error={membership.error} />
      </td>
      <td className="py-2 @max-[760px]:hidden">
        <TwoFactorState
          on={member.two_factor}
          required={required}
          note={required ? "Can't act here until they add one" : undefined}
        />
      </td>
      <td
        className={`py-2 @max-[900px]:hidden ${access ? "text-mut" : "text-faint"}`}
      >
        {access || "none"}
      </td>
      <td className="py-2 text-faint @max-[900px]:hidden">
        {day(member.created_at)}
      </td>
      <td className="py-1.5 text-right @min-[760px]:w-full">
        <MoreMenu label={`More for ${email}`}>
          {(close) => (
            <>
              <MoreItem
                close={close}
                cli={`dock can ${email}`}
                onClick={onOpen}
              >
                What they can do
              </MoreItem>
              {!you && (
                <>
                  <MoreSeparator />
                  <MoreItem
                    close={close}
                    danger
                    cli={`dock org member remove ${email}`}
                    onClick={() => setAsking(true)}
                  >
                    Remove from the organization…
                  </MoreItem>
                </>
              )}
            </>
          )}
        </MoreMenu>
        <div className="contents text-left whitespace-normal">
          {asking && (
            <Confirm
              danger
              action={`Remove ${email}`}
              cli={`dock org member remove ${email}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(id, { onSuccess: () => setAsking(false) })
              }
              onCancel={() => setAsking(false)}
            >
              They lose access to this organization's projects right away
              {access ? `, and their ${access} here stop working` : ""}. Their
              account stays, and an admin can invite them again.
            </Confirm>
          )}
        </div>
      </td>
    </tr>
  );
}

function GroupsField({
  email,
  groups,
  allGroups,
  pending,
  onToggle,
}: {
  email: string;
  groups: string[];
  allGroups: string[];
  pending: boolean;
  onToggle: (group: string, add: boolean) => void;
}) {
  if (allGroups.length === 0) return <span className="text-mut">none</span>;
  const shown = groups.length ? groups.join(", ") : "No group";
  return (
    <Menu
      label={`Groups of ${email}: ${shown}`}
      button={
        <span className="field inline-flex max-w-[280px] items-center gap-2 py-0.5 text-left">
          <span className={`truncate ${groups.length ? "" : "text-mut"}`}>
            {shown}
          </span>
          <span aria-hidden className="ml-auto text-mut">
            ▾
          </span>
        </span>
      }
    >
      {() =>
        allGroups.map((g) => {
          const member = groups.includes(g);
          return (
            <button
              key={g}
              type="button"
              role="menuitemcheckbox"
              aria-checked={member}
              disabled={pending}
              title={`dock group ${member ? "remove" : "add"} ${g} ${email}`}
              className={menuItem}
              onClick={() => onToggle(g, !member)}
            >
              <span aria-hidden className="w-3 text-ok">
                {member ? "✓" : ""}
              </span>
              {g}
            </button>
          );
        })
      }
    </Menu>
  );
}

function MailNote({ mail }: { mail: Invite["mail"] }) {
  if (!mail) return null;
  if (mail.status === "failed")
    return (
      <span className="text-xs text-fail" title={mail.error}>
        {" "}
        · email failed
      </span>
    );
  return (
    <span className="text-xs text-faint">
      {" "}
      · {mail.status === "sent" ? "emailed" : "emailing"}
      {mail.at && ` ${ago(mail.at)}`}
    </span>
  );
}

function InviteRow({
  invite,
  enforce,
  onLink,
}: {
  invite: Invite;
  /** Groups decide: the role shows as what they join with (ADR 0080). */
  enforce: boolean;
  onLink: (link: InviteLinkInfo) => void;
}) {
  const { id, email, role, expires_at } = invite;
  const revoke = useRevokeInvite();
  const [revoking, setRevoking] = useState(false);
  const renew = useRenewInvite();
  const [renewing, setRenewing] = useState(false);
  return (
    <tr className="*:align-middle">
      <td className="py-2 @max-[760px]:w-full">
        <span className="flex items-center gap-2.5">
          <Avatar />
          <span className="text-mut">
            <Long className="@max-[760px]:w-auto @max-[760px]:max-w-none max-w-[clamp(220px,20vw,300px)]">
              {email}
            </Long>
            <span className="mt-0.5 block">
              <StateText
                state={
                  invite.expired
                    ? { tone: "mut", label: "invite expired" }
                    : { tone: "warn", label: "invited" }
                }
              />
              <MailNote mail={invite.mail} />
              <span className="text-xs @min-[760px]:hidden"> as {role}</span>
            </span>
          </span>
        </span>
      </td>
      {enforce ? (
        <td className="py-2 text-mut @max-[760px]:hidden">invited as {role}</td>
      ) : (
        <>
          <td className="py-2 text-mut">{role}</td>
          <td className="@max-[760px]:hidden" />
        </>
      )}
      <td className="@max-[760px]:hidden" />
      <td className="py-2 whitespace-nowrap text-faint @max-[900px]:hidden">
        {invite.expired ? "expired" : `until ${day(expires_at)}`}
      </td>
      <td className="@max-[900px]:hidden" />
      <td className="py-1.5 text-right @min-[760px]:w-full">
        <MoreMenu label={`More for the invite to ${email}`}>
          {(close) => (
            <>
              <MoreItem close={close} onClick={() => setRenewing(true)}>
                New link…
              </MoreItem>
              <MoreSeparator />
              <MoreItem
                close={close}
                danger
                cli={`dock org invites revoke ${id}`}
                disabled={revoke.isPending}
                onClick={() => setRevoking(true)}
              >
                Revoke invite…
              </MoreItem>
            </>
          )}
        </MoreMenu>
        <div className="contents text-left whitespace-normal">
          {revoking && (
            <Confirm
              danger
              action="Revoke invite"
              title={`Revoke the invite for ${email}?`}
              cli={`dock org invites revoke ${id}`}
              pending={revoke.isPending}
              error={revoke.error}
              onConfirm={() =>
                revoke.mutate(id, { onSuccess: () => setRevoking(false) })
              }
              onCancel={() => setRevoking(false)}
            >
              Their link stops working. You can invite them again.
            </Confirm>
          )}
          {renewing && (
            <Confirm
              action="Make a new link"
              title={`New invite link for ${email}?`}
              cli={`dock org invite ${email} --role ${role} && dock org invites revoke ${id}`}
              pending={renew.isPending}
              error={renew.error}
              onConfirm={() =>
                renew.mutate(
                  { id, email, role },
                  {
                    onSuccess: (c) => {
                      setRenewing(false);
                      onLink(linkInfo(c));
                    },
                  },
                )
              }
              onCancel={() => setRenewing(false)}
            >
              The link sent earlier stops working. The new one is shown once,
              for 7 days, with the same role ({role}).
            </Confirm>
          )}
        </div>
      </td>
    </tr>
  );
}
