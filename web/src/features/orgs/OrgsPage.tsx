import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { Fragment, type ReactNode, useState } from "react";
import { currentOrg, setOrg } from "../../api/client";
import { useSession } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { day, plural, size } from "../../ui/format";
import {
  Button,
  Confirm,
  DialogFoot,
  ErrorText,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Page,
  PageBar,
  StateText,
} from "../../ui/kit";
import { accountsQuery } from "../console/accounts";
import {
  autofocus,
  Field,
  Fields,
  Footer,
  input,
  invalid,
  nameProblem,
  toName,
  useValidation,
} from "../create/form";
import {
  NewOrgEnvironments,
  useNewOrgEnvironments,
} from "../create/OrgServers";
import {
  InviteLink,
  type InviteLinkInfo,
  LocalLinkNote,
  linkInfo,
  useInviteBase,
} from "../org/inviteLink";
import {
  type ConsoleOrg,
  type Role,
  useAddConsoleMember,
  useConsoleInvites,
  useConsoleMembers,
  useConsoleOrgs,
  useCreateConsoleInvite,
  useCreateConsoleOrg,
  useDeleteConsoleOrg,
  useJoinConsoleOrg,
  useRemoveConsoleMember,
  useRenameConsoleOrg,
  useRevokeConsoleInvite,
  useSetConsoleMemberRole,
  useStopConsoleOrg,
  useSuspendConsoleOrg,
} from "./data";

// The console's Organizations page (ADR 0062, mock B): every org, biggest

const cores = (percent: number) => (percent / 100).toFixed(2);

function growth(o: ConsoleOrg): number | null {
  const { cpu_percent: now, cpu_week_ago_percent: then } = o.usage;
  return then >= 5 ? Math.round((100 * (now - then)) / then) : null;
}

const FAST = 50;

const statusState = {
  active: { tone: "ok", label: "active" },
  suspended: { tone: "mut", label: "suspended" },
  no_admin: { tone: "warn", label: "no admin" },
} as const;

export function OrgsPage({ selected }: { selected?: string }) {
  const orgs = useConsoleOrgs(true);
  const navigate = useNavigate();
  const [creating, setCreating] = useState(false);
  useShortcuts([
    { key: "n", label: "new organization", run: () => setCreating(true) },
  ]);
  const [created, setCreated] = useState<string>();
  const current = orgs.find((o) => o.slug === selected) ?? orgs[0];
  const maxCPU = Math.max(1, ...orgs.map((o) => o.usage.cpu_percent));
  const maxMem = Math.max(1, ...orgs.map((o) => o.usage.memory_bytes));
  const totals = orgs.reduce(
    (t, o) => ({
      services: t.services + o.services,
      cpu: t.cpu + o.usage.cpu_percent,
      memory: t.memory + o.usage.memory_bytes,
    }),
    { services: 0, cpu: 0, memory: 0 },
  );
  const pick = async (slug: string) => {
    await navigate({
      to: "/console/orgs",
      search: { org: slug },
      replace: true,
    });
    // On a narrow page the details are under the table.
    document
      .getElementById("org-details")
      ?.scrollIntoView({ block: "nearest" });
  };
  return (
    <>
      <PageBar
        title="Organizations"
        after={
          <span className="text-mut max-sm:hidden">
            {orgs.length} · {plural(totals.services, "service")} ·{" "}
            {cores(totals.cpu)} CPU · {size(totals.memory)}
          </span>
        }
        actions={
          <Button primary onClick={() => setCreating(true)}>
            New organization <kbd>N</kbd>
          </Button>
        }
      />
      {creating && (
        <CreateOrg
          taken={orgs.map((o) => o.slug)}
          onCreated={(slug) => {
            setCreating(false);
            setCreated(slug);
            pick(slug);
          }}
          onClose={() => setCreating(false)}
        />
      )}
      <Page>
        <div className="@container">
          <div className="grid gap-x-8 gap-y-6 @min-[1100px]:grid-cols-[minmax(0,1fr)_360px]">
            <div className="@container min-w-0 overflow-x-auto border-t border-line">
              <table>
                <thead>
                  <tr>
                    <th className="w-full">Organization</th>
                    <th className="text-right @max-[480px]:hidden">Services</th>
                    <th className="text-right">CPU</th>
                    <th className="text-right">Memory</th>
                    <th className="text-right @max-[480px]:hidden">Volumes</th>
                    <th className="text-right @max-[480px]:hidden">
                      Bandwidth 30d
                    </th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {orgs.map((o) => {
                    const up = growth(o);
                    return (
                      <tr
                        key={o.slug}
                        data-selected={o.slug === current?.slug}
                        onClick={() => pick(o.slug)}
                        className="cursor-pointer hover:bg-hover data-[selected=true]:bg-sel [&>td]:align-top"
                      >
                        <td className="py-2 wrap-anywhere whitespace-normal">
                          <Link
                            to="/console/orgs"
                            search={{ org: o.slug }}
                            replace
                            className="font-semibold text-fg no-underline"
                          >
                            {o.slug}
                          </Link>{" "}
                          {o.status !== "active" && (
                            <StateText state={statusState[o.status]} />
                          )}
                          <span className="block text-xs text-mut">
                            {plural(o.members, "member")}
                          </span>
                        </td>
                        <td className="py-2 text-right tabular-nums @max-[480px]:hidden">
                          {o.services}
                        </td>
                        <td className="py-2 text-right tabular-nums">
                          <Bar
                            share={o.usage.cpu_percent / maxCPU}
                            hot={up !== null && up >= FAST}
                          />
                          {cores(o.usage.cpu_percent)}
                          {up !== null && up >= FAST && (
                            <span className="ml-1 text-xs text-warn @max-[640px]:block">
                              +{up}%
                            </span>
                          )}
                        </td>
                        <td className="py-2 text-right tabular-nums">
                          <Bar share={o.usage.memory_bytes / maxMem} />
                          {size(o.usage.memory_bytes)}
                        </td>
                        <td className="py-2 text-right tabular-nums @max-[480px]:hidden">
                          {o.usage.volume_read_at
                            ? size(o.usage.volume_bytes)
                            : "·"}
                        </td>
                        <td className="py-2 text-right tabular-nums @max-[480px]:hidden">
                          {size(o.usage.bandwidth_bytes)}
                        </td>
                        <td className="w-6 py-2 text-faint" aria-hidden>
                          ›
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
            {current && (
              <Detail
                key={current.slug}
                org={current}
                initial={current.slug === created ? "members" : undefined}
              />
            )}
          </div>
        </div>
      </Page>
    </>
  );
}

function Bar({ share, hot }: { share: number; hot?: boolean }) {
  return (
    <span className="mr-2 inline-block h-1 w-14 @max-[640px]:hidden overflow-hidden rounded-full bg-chip align-middle">
      <span
        className={`block h-full rounded-full ${hot ? "bg-warn" : "bg-sec"}`}
        style={{ width: `${Math.max(2, Math.min(100, 100 * share))}%` }}
      />
    </span>
  );
}

/** An email that breaks before its @ when it doesn't fit on one line. */
function Email({ address }: { address: string }) {
  return address.split(/(?=@)/).map((part, i) => (
    <Fragment key={part}>
      {i > 0 && <wbr />}
      {part}
    </Fragment>
  ));
}

type Opened = "rename" | "members" | "join" | "stop" | "suspend" | "delete";

function Detail({ org: o, initial }: { org: ConsoleOrg; initial?: Opened }) {
  const [open, setOpen] = useState<Opened | null>(initial ?? null);
  const up = growth(o);
  const close = () => setOpen(null);
  const u = o.usage;
  return (
    <aside
      id="org-details"
      aria-label={`Organization ${o.slug}`}
      className="flex scroll-mb-4 flex-col gap-4 border-t border-line pt-2 wrap-anywhere"
    >
      <div>
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="mr-auto flex items-center gap-2 text-lg font-semibold">
            {o.slug} <StateText state={statusState[o.status]} />
          </h2>
          <Button small onClick={() => setOpen("members")}>
            People
          </Button>
          <Button small onClick={() => setOpen("join")}>
            Join…
          </Button>
          <MoreMenu label={`More for ${o.slug}`}>
            {(done) => (
              <>
                <MoreItem close={done} onClick={() => setOpen("rename")}>
                  Rename…
                </MoreItem>
                <MoreItem
                  close={done}
                  disabled={o.services === 0}
                  onClick={() => setOpen("stop")}
                >
                  Stop all services…
                </MoreItem>
                <MoreItem close={done} onClick={() => setOpen("suspend")}>
                  {o.status === "suspended" ? "Unsuspend…" : "Suspend…"}
                </MoreItem>
                <MoreSeparator />
                <MoreItem close={done} danger onClick={() => setOpen("delete")}>
                  Delete organization…
                </MoreItem>
              </>
            )}
          </MoreMenu>
        </div>
        <p className="text-xs text-mut">
          {o.name} · created {day(o.created_at)}
          {o.owner && (
            <>
              {" "}
              by <Email address={o.owner} />
            </>
          )}
          {o.suspended_at && (
            <>
              {" "}
              · suspended {day(o.suspended_at)}
              {o.suspended_by && (
                <>
                  {" "}
                  by <Email address={o.suspended_by} />
                </>
              )}
            </>
          )}
        </p>
      </div>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1 text-xs [&_dt]:text-mut">
        <dt>Admins</dt>
        <dd>
          {o.admins?.length ? (
            o.admins.map((email) => (
              <span key={email} className="block pl-2 -indent-2">
                <Email address={email} />
              </span>
            ))
          ) : (
            <span className="text-warn">none</span>
          )}
        </dd>
        <dt>Members</dt>
        <dd>{o.members}</dd>
        <dt>Size</dt>
        <dd>
          {plural(o.projects, "project")}, {plural(o.services, "service")}
        </dd>
        <dt>CPU</dt>
        <dd>
          {cores(u.cpu_percent)}
          {up !== null && (
            <span className={up >= FAST ? "text-warn" : "text-mut"}>
              {" "}
              {up >= 0 ? "+" : ""}
              {up}% in 7 days
            </span>
          )}
        </dd>
        <dt>Memory</dt>
        <dd>{size(u.memory_bytes)}</dd>
        <dt>Volumes</dt>
        <dd>{u.volume_read_at ? size(u.volume_bytes) : "not read yet"}</dd>
        <dt>Backups</dt>
        <dd>{size(u.backup_bytes)}</dd>
        <dt>Images</dt>
        <dd>{plural(u.images, "image")} in the registry</dd>
        <dt>Bandwidth</dt>
        <dd>{size(u.bandwidth_bytes)} in 30 days</dd>
      </dl>
      <p className="text-xs text-mut">
        You see how much it uses, not its variables, logs, data or code. Join it
        to see those.
      </p>
      {open === "rename" && <Rename org={o} onClose={close} />}
      {open === "members" && <Members org={o} onClose={close} />}
      {open === "join" && <Join org={o} onClose={close} />}
      {open === "stop" && <Stop org={o} onClose={close} />}
      {open === "suspend" && <Suspend org={o} onClose={close} />}
      {open === "delete" && <Delete org={o} onClose={close} />}
    </aside>
  );
}

type DialogProps = { org: ConsoleOrg; onClose: () => void };

function CreateOrg({
  taken,
  onCreated,
  onClose,
}: {
  taken: readonly string[];
  onCreated: (slug: string) => void;
  onClose: () => void;
}) {
  const create = useCreateConsoleOrg();
  const [slug, setSlug] = useState("");
  const [name, setName] = useState("");
  const v = useValidation();
  const envs = useNewOrgEnvironments(v);
  const problem = nameProblem("org", slug, taken);
  const slugError = problem ?? v.required(!slug, "Enter a slug, like acme.");
  return (
    <Dialog title="New organization" onClose={onClose}>
      <form
        ref={v.form}
        aria-label="New organization"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!slug && !problem && !envs.wrong)) return;
          create.mutate(
            {
              slug,
              ...(name.trim() && { name: name.trim() }),
              environments: envs.request,
            },
            { onSuccess: (o) => onCreated(o.slug) },
          );
        }}
      >
        <Fields>
          <Field
            label="Slug"
            error={slugError}
            note={`Its address: ${window.location.host}/${slug || "acme"}`}
          >
            <input
              ref={autofocus}
              value={slug}
              onChange={(e) => setSlug(toName(e.target.value))}
              placeholder="acme"
              spellCheck={false}
              autoComplete="off"
              aria-invalid={!!slugError}
              className={`${input} ${invalid(slugError)}`}
            />
          </Field>
          <Field label="Name" note="Optional; the slug if empty.">
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Acme"
              autoComplete="off"
              className={input}
            />
          </Field>
        </Fields>
        {envs.show && <NewOrgEnvironments {...envs} />}
        <p className="mt-3 text-xs text-mut">
          Nobody is in it yet, not even you. Invite its admin next.
        </p>
        <Footer
          submit="Create organization"
          pending={create.isPending}
          problem={v.problem([!slug && "a slug"], !!problem || envs.wrong)}
          error={create.error}
          cli={[]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

/**
 * An org's name and slug (ADR 0064). A new slug asks first: the org's
 * pages move, and its old address keeps working.
 */
function Rename({ org, onClose }: DialogProps) {
  const rename = useRenameConsoleOrg();
  const navigate = useNavigate();
  const [name, setName] = useState(org.name);
  const [slug, setSlug] = useState(org.slug);
  const [asking, setAsking] = useState(false);
  const want = { name: name.trim(), slug: slug.trim() };
  const moved = want.slug !== org.slug;
  const problem = moved ? nameProblem("org", want.slug) : undefined;
  const changed = moved || (want.name !== org.name && want.name !== "");
  const save = () =>
    rename.mutate(
      {
        org: org.slug,
        name: want.name !== org.name ? want.name : undefined,
        slug: moved ? want.slug : undefined,
      },
      {
        onSuccess: (o) => {
          if (currentOrg() === org.slug) setOrg(o.slug);
          if (moved)
            navigate({
              to: "/console/orgs",
              search: { org: o.slug },
              replace: true,
            });
          onClose();
        },
      },
    );
  return (
    <Dialog title={`Rename ${org.slug}`} onClose={onClose}>
      <form
        aria-label={`Rename ${org.slug}`}
        onSubmit={(e) => {
          e.preventDefault();
          if (!changed || problem) return;
          if (moved) setAsking(true);
          else save();
        }}
      >
        <Fields>
          <Field label="Name">
            <input
              className="field"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field
            label="Slug"
            error={problem}
            note={
              moved
                ? `Its pages move to /${want.slug}/. Links to /${org.slug}/ keep working.`
                : "Its address. Old links keep working after a change."
            }
          >
            <input
              className={`field font-mono ${invalid(problem)}`}
              value={slug}
              maxLength={32}
              spellCheck={false}
              autoComplete="off"
              aria-invalid={!!problem}
              onChange={(e) => setSlug(toName(e.target.value))}
            />
          </Field>
        </Fields>
        <Footer
          submit="Save"
          pending={rename.isPending}
          disabled={!changed || !!problem}
          reason=""
          error={rename.error}
          cli={[]}
          onClose={onClose}
        />
      </form>
      {asking && (
        <Confirm
          action={`Move ${org.slug} to /${want.slug}`}
          pending={rename.isPending}
          error={rename.error}
          onConfirm={save}
          onCancel={() => setAsking(false)}
        >
          Its pages move from <b>/{org.slug}/...</b> to <b>/{want.slug}/...</b>,
          and the CLI takes <b>--org {want.slug}</b>. Links, bookmarks, scripts
          and CLI contexts that use <b>{org.slug}</b> keep working until another
          organization takes that slug. Its admins see the change in their
          activity log.
        </Confirm>
      )}
    </Dialog>
  );
}

const roles: Role[] = ["read", "deploy", "admin"];

function Members({ org, onClose }: DialogProps) {
  const members = useConsoleMembers(org.slug);
  const invites = useConsoleInvites(org.slug);
  const setRole = useSetConsoleMemberRole();
  const remove = useRemoveConsoleMember();
  const revoke = useRevokeConsoleInvite();
  const add = useAddConsoleMember();
  const invite = useCreateConsoleInvite();
  const base = useInviteBase(true);
  const accounts = useQuery(accountsQuery());
  const [email, setEmail] = useState("");
  const [role, setNewRole] = useState<Role>(
    org.admins?.length ? "read" : "admin",
  );
  const [link, setLink] = useState<InviteLinkInfo>();
  const [removing, setRemoving] = useState<{ id: number; email: string }>();
  const typed = email.trim();
  const valid = /^[^\s@]+@[^\s@]+$/.test(typed);
  const existing = accounts.data?.some(
    (a) => a.email.toLowerCase() === typed.toLowerCase(),
  );
  const pending = invite.isPending || add.isPending;
  const empty = members.data?.length === 0 && invites.data?.length === 0;
  return (
    <Dialog title={`People of ${org.slug}`} onClose={onClose} wide>
      <div className="flex flex-col gap-3">
        {link && (
          <InviteLink
            link={link}
            live={invites.data?.find((i) => i.id === link.id)?.mail}
            url={`${base.base}/invite/${link.code}`}
            note={base.local && <LocalLinkNote operator />}
            again="revoke it and invite them again for another."
            onDone={() => setLink(undefined)}
          />
        )}
        {empty ? (
          <p className="text-xs text-mut">
            Nobody yet. Invite its first admin below.
          </p>
        ) : (
          <table>
            <tbody>
              {members.data?.map((m) => (
                <tr key={m.id}>
                  <td className="w-full py-1.5 wrap-anywhere whitespace-normal">
                    {m.name || <Email address={m.email} />}
                    <span className="block text-xs text-mut">
                      {m.name && <Email address={m.email} />}
                      {m.name && m.expires_at && " · "}
                      {m.expires_at && <>operator, until {day(m.expires_at)}</>}
                    </span>
                  </td>
                  <td className="py-1.5">
                    <select
                      aria-label={`Role of ${m.email}`}
                      className="field min-h-[24px] py-0.5 text-xs"
                      value={m.role}
                      disabled={setRole.isPending}
                      onChange={(e) =>
                        setRole.mutate({
                          org: org.slug,
                          user: m.id,
                          role: e.target.value as Role,
                        })
                      }
                    >
                      {roles.map((r) => (
                        <option key={r} value={r}>
                          {r}
                        </option>
                      ))}
                    </select>
                  </td>
                  <td className="py-1.5 text-right">
                    <Button
                      small
                      disabled={remove.isPending}
                      onClick={() => setRemoving(m)}
                    >
                      Remove
                    </Button>
                  </td>
                </tr>
              ))}
              {invites.data?.map((i) => (
                <tr key={`invite-${i.id}`}>
                  <td className="py-1.5 wrap-anywhere whitespace-normal text-mut">
                    <Email address={i.email} />
                    <span className="block text-xs">
                      {i.expired ? (
                        <StateText state={{ tone: "mut", label: "expired" }} />
                      ) : (
                        <>
                          <StateText
                            state={{ tone: "warn", label: "invited" }}
                          />{" "}
                          until {day(i.expires_at)}
                        </>
                      )}
                    </span>
                  </td>
                  <td className="py-1.5 text-xs text-mut">{i.role}</td>
                  <td className="py-1.5 text-right">
                    <Button
                      small
                      disabled={revoke.isPending}
                      onClick={() => revoke.mutate({ org: org.slug, id: i.id })}
                    >
                      Revoke
                    </Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <ErrorText
          error={
            members.error ?? invites.error ?? setRole.error ?? revoke.error
          }
        />
        {removing && (
          <Confirm
            danger
            action="Remove"
            title={`Remove ${removing.email} from ${org.slug}?`}
            pending={remove.isPending}
            error={remove.error}
            onConfirm={() =>
              remove.mutate(
                { org: org.slug, user: removing.id },
                { onSuccess: () => setRemoving(undefined) },
              )
            }
            onCancel={() => {
              remove.reset();
              setRemoving(undefined);
            }}
          >
            They lose access to {org.slug} now. Their account stays.
          </Confirm>
        )}
        {base.local && !link && <LocalLinkNote operator />}
        <form
          className="flex flex-wrap items-end gap-2 border-t border-line pt-3"
          onSubmit={(e) => {
            e.preventDefault();
            if (!valid || existing === undefined) return;
            if (existing) {
              add.mutate(
                { org: org.slug, email: typed, role },
                { onSuccess: () => setEmail("") },
              );
              return;
            }
            invite.mutate(
              { org: org.slug, email: typed, role },
              {
                onSuccess: (c) => {
                  setEmail("");
                  setLink(linkInfo(c));
                },
              },
            );
          }}
        >
          <label className="flex flex-1 flex-col gap-1.5 text-xs text-mut">
            Email
            <input
              className="field"
              type="email"
              placeholder="name@company.com"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
            />
          </label>
          <select
            aria-label="Role"
            className="field"
            value={role}
            onChange={(e) => setNewRole(e.target.value as Role)}
          >
            {roles.map((r) => (
              <option key={r} value={r}>
                {r}
              </option>
            ))}
          </select>
          <Button
            type="submit"
            primary
            disabled={!valid || existing === undefined || pending}
          >
            {existing ? "Add" : "Create invite link"}
          </Button>
          {!link && (
            <p className="basis-full text-xs text-faint">
              {existing
                ? "They have an account here, so they are added at once."
                : "An invite gives you a link to send them, also emailed when this Dock sends email. It works once, for 7 days, for that address."}
            </p>
          )}
        </form>
        <DialogFoot
          note={
            <ErrorText error={invite.error ?? add.error ?? accounts.error} />
          }
        >
          <Button onClick={onClose}>Done</Button>
        </DialogFoot>
      </div>
    </Dialog>
  );
}

const joinHours = [1, 4, 24];

function Join({ org, onClose }: DialogProps) {
  const join = useJoinConsoleOrg();
  const me = useSession();
  const [hours, setHours] = useState(1);
  return (
    <Dialog title={`Join ${org.slug} as operator?`} onClose={onClose}>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          join.mutate({ org: org.slug, hours });
        }}
      >
        {join.data ? (
          <p className="text-xs text-sec">
            You are an admin of {org.slug} until{" "}
            {new Date(join.data.expires_at).toLocaleString()}.{" "}
            <Link to="/$org" params={{ org: org.slug }} preload={false}>
              Open {org.slug}
            </Link>
          </p>
        ) : (
          <div className="flex flex-col gap-2 text-xs text-sec">
            <p>
              You become an admin of <b>{org.slug}</b>, so you can see its
              projects, variables, logs and data. Its admins see that you joined
              in their activity log, and the membership ends by itself.
            </p>
            <label className="flex items-center gap-2 text-xs text-mut">
              For
              <select
                className="field"
                value={hours}
                onChange={(e) => setHours(Number(e.target.value))}
              >
                {joinHours.map((h) => (
                  <option key={h} value={h}>
                    {plural(h, "hour")}
                  </option>
                ))}
              </select>
            </label>
          </div>
        )}
        <DialogFoot note={<ErrorText error={join.error} />}>
          <Button onClick={onClose}>{join.data ? "Done" : "Cancel"}</Button>
          {!join.data && (
            <Button
              type="submit"
              primary
              disabled={join.isPending || me?.kind !== "user"}
            >
              Join for {plural(hours, "hour")}
            </Button>
          )}
        </DialogFoot>
      </form>
    </Dialog>
  );
}

function Stop({ org, onClose }: DialogProps) {
  const stop = useStopConsoleOrg();
  return (
    <Confirm
      danger
      action={`Stop ${plural(org.services, "service")}`}
      title={`Stop every service of ${org.slug}?`}
      pending={stop.isPending}
      error={stop.error}
      onConfirm={() => stop.mutate(org.slug, { onSuccess: onClose })}
      onCancel={onClose}
    >
      Its sites go down: their domains show the 503 page. Volumes, variables and
      releases stay, and starting or deploying a service runs it again.
    </Confirm>
  );
}

function Suspend({ org, onClose }: DialogProps) {
  const suspend = useSuspendConsoleOrg();
  const lifting = org.status === "suspended";
  const text: ReactNode = lifting
    ? "Its members can deploy and change things again."
    : "Its apps keep running, but every deploy and change is refused, and its members and tokens may only read, until you unsuspend it.";
  return (
    <Confirm
      danger={!lifting}
      action={lifting ? "Unsuspend" : "Suspend"}
      title={`${lifting ? "Unsuspend" : "Suspend"} ${org.slug}?`}
      pending={suspend.isPending}
      error={suspend.error}
      onConfirm={() =>
        suspend.mutate(
          { org: org.slug, suspend: !lifting },
          { onSuccess: onClose },
        )
      }
      onCancel={onClose}
    >
      {text}
    </Confirm>
  );
}

function Delete({ org, onClose }: DialogProps) {
  const del = useDeleteConsoleOrg();
  return (
    <Confirm
      danger
      typed={org.slug}
      action={`Delete ${org.slug}`}
      title={`Delete ${org.slug}?`}
      pending={del.isPending}
      error={del.error}
      onConfirm={() => del.mutate(org.slug, { onSuccess: onClose })}
      onCancel={onClose}
    >
      {org.projects > 0 ? (
        <>
          Its <b>{plural(org.projects, "project")}</b> are archived: every
          service stops, volumes and history are kept. Its members, invites,
          variables and tokens are removed, and nobody can sign in to it.
        </>
      ) : (
        <>
          Its members, invites, variables and tokens are removed. Its activity
          log stays.
        </>
      )}
    </Confirm>
  );
}
