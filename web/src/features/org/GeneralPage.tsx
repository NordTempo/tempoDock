import {
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { setOrg } from "../../api/client";
import { queries, useIsAdmin, useSession } from "../../data/queries";
import { CliHint } from "../../ui/CliHint";
import { day, plural } from "../../ui/format";
import {
  Act,
  Button,
  Check,
  Confirm,
  ErrorText,
  Page,
  SectionHead,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import { shellQuote } from "../../ui/shellQuote";
import { nameProblem, Saved, toName, useValidation } from "../create/form";
import {
  orgQueries,
  useDeleteOrg,
  useLeaveOrg,
  useRenameOrg,
  useSetLockSettings,
  useSetOrgTwoFactor,
} from "./data";
import { OrgSettingsBar } from "./SettingsBar";

/**
 * The organization itself: its name, address (slug, which admins may
 * change), whether members
 * must sign in with a second factor or single sign-on, locked
 * environments (admins), leaving it, and deleting it while it has no
 * projects. Archived projects have their own section (ArchivedPage).
 */
export function GeneralPage() {
  const org = useSuspenseQuery(orgQueries.org()).data;
  const admin = useIsAdmin();
  const user = useSession()?.kind === "user";
  const rename = useRenameOrg();
  const [name, setName] = useState(org.name);
  const v = useValidation();
  const nameError = v.required(!name.trim(), "Enter a name.");
  return (
    <>
      <OrgSettingsBar />
      <Page measure="max-w-[860px]">
        <dl className="props">
          <dt>Name</dt>
          <dd>
            {admin ? (
              <form
                ref={v.form}
                className="flex flex-wrap items-center gap-2"
                onSubmit={(e) => {
                  e.preventDefault();
                  if (v.check(!!name.trim()))
                    rename.mutate({ name: name.trim() });
                }}
                onKeyDown={(e) => {
                  if (e.key !== "Escape") return;
                  rename.reset();
                  setName(org.name);
                }}
              >
                <input
                  aria-label="Name"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  aria-invalid={!!nameError}
                  className={`field min-w-0 flex-[1_1_200px] py-[5px] sm:max-w-[320px] ${nameError ? "border-fail" : ""}`}
                />
                {name.trim() !== org.name && (
                  <>
                    <Act
                      small
                      primary
                      type="submit"
                      cli={`dock org rename ${shellQuote(name.trim())}`}
                      disabled={rename.isPending}
                    >
                      Save
                    </Act>
                    <Button
                      small
                      onClick={() => {
                        rename.reset();
                        setName(org.name);
                      }}
                    >
                      Cancel
                    </Button>
                  </>
                )}
                {nameError && (
                  <span role="alert" className="text-xs text-fail">
                    {nameError}
                  </span>
                )}
                <Saved ok={rename.isSuccess && name.trim() === org.name} />
                <ErrorText error={rename.error} />
              </form>
            ) : (
              org.name
            )}
          </dd>
          <dt>Address</dt>
          <dd className={admin ? undefined : "font-mono"}>
            {admin ? (
              <SlugField slug={org.slug} name={org.name} />
            ) : (
              <>
                {window.location.host}/<b className="font-medium">{org.slug}</b>
              </>
            )}
          </dd>
          <dt>Sign-in</dt>
          <dd>
            <RequireTwoFactor on={org.require_two_factor} admin={admin} />
          </dd>
          <dt>Your role</dt>
          <dd>{org.role}</dd>
          <dt>Created</dt>
          <dd>{day(org.created_at)}</dd>
        </dl>
        {admin && <LockSettings />}
        {(user || admin) && (
          <section aria-label="Leave or delete">
            <div className="flex flex-col border-t border-fail-edge">
              {user && <Leave name={org.name} admin={admin} />}
              {admin && <Delete name={org.name} slug={org.slug} />}
            </div>
          </section>
        )}
      </Page>
    </>
  );
}

/**
 * The org's slug, its address, for admins (ADR 0064): changing it asks
 * first, then moves the app to the same page at the new address. The old
 * slug keeps working for links, bookmarks and CLI contexts.
 */
function SlugField({ slug, name }: { slug: string; name: string }) {
  const rename = useRenameOrg();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [next, setNext] = useState(slug);
  const [asking, setAsking] = useState(false);
  const want = next.trim();
  const changed = want !== slug;
  const problem = changed ? nameProblem("org", want) : undefined;
  const cli = `dock org rename --slug ${want}`;
  const cancel = () => {
    rename.reset();
    setNext(slug);
  };
  return (
    <span className="flex flex-col gap-1">
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          if (changed && !problem) setAsking(true);
        }}
        onKeyDown={(e) => {
          if (e.key === "Escape") cancel();
        }}
      >
        <span className="flex min-w-0 flex-[1_1_220px] items-center gap-1 font-mono sm:max-w-[320px]">
          <span className="truncate text-mut">{window.location.host}/</span>
          <input
            aria-label="Slug"
            value={next}
            maxLength={32}
            spellCheck={false}
            autoComplete="off"
            onChange={(e) => setNext(toName(e.target.value))}
            aria-invalid={!!problem}
            className={`field min-w-[120px] flex-1 py-[5px] font-mono ${problem ? "border-fail" : ""}`}
          />
        </span>
        {changed && (
          <>
            <Act small primary type="submit" cli={cli} disabled={!!problem}>
              Save
            </Act>
            <Button small onClick={cancel}>
              Cancel
            </Button>
          </>
        )}
        {problem && (
          <span role="alert" className="text-xs text-fail">
            {problem}
          </span>
        )}
      </form>
      {changed && !problem && (
        <span className="text-xs text-mut">
          Addresses move to /{want}/... Old links to /{slug}/ keep working.
        </span>
      )}
      {asking && (
        <Confirm
          action={`Move ${name} to /${want}`}
          cli={cli}
          pending={rename.isPending}
          error={rename.error}
          onConfirm={() =>
            rename.mutate(
              { slug: want },
              {
                onSuccess: async (o) => {
                  setAsking(false);
                  setNext(o.slug);
                  setOrg(o.slug);
                  await queryClient.invalidateQueries({ queryKey: ["orgs"] });
                  await navigate({
                    to: "/$org/settings/general",
                    params: { org: o.slug },
                    replace: true,
                  });
                  notify(`Moved to /${o.slug}`);
                },
              },
            )
          }
          onCancel={() => setAsking(false)}
        >
          Its pages move from <b>/{slug}/...</b> to <b>/{want}/...</b>, and the
          CLI takes <b>--org {want}</b>. Links, bookmarks, scripts and CLI
          contexts that use <b>{slug}</b> keep working until another
          organization takes that slug.
        </Confirm>
      )}
    </span>
  );
}

const TTL_MIN = 1;
const TTL_MAX = 720;

/**
 * Locked environments (ADR 0044): whether new production environments
 * start locked, and how long an access request waits for a decision.
 */
function LockSettings() {
  const settings = useSuspenseQuery(orgQueries.lockSettings()).data;
  const save = useSetLockSettings();
  const current = settings.request_ttl_hours ?? 24;
  const [hours, setHours] = useState(String(current));
  const n = Number(hours);
  const valid = Number.isInteger(n) && n >= TTL_MIN && n <= TTL_MAX;
  return (
    <section aria-labelledby="locks">
      <SectionHead id="locks">Locked environments</SectionHead>
      <dl className="props">
        <dt>New environments</dt>
        <dd>
          <span className="flex flex-wrap items-center gap-2">
            <Check
              label="Lock new production environments"
              title={`dock org locks --lock-production ${settings.lock_production ? "off" : "on"}`}
              checked={settings.lock_production}
              disabled={save.isPending}
              onChange={(lock_production) => save.mutate({ lock_production })}
            />
            <Saved
              ok={
                save.isSuccess &&
                save.variables?.request_ttl_hours === undefined
              }
            />
          </span>
        </dd>
        <dt>Access requests</dt>
        <dd>
          <form
            className="flex flex-wrap items-center gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              if (!valid) return;
              save.mutate({
                lock_production: settings.lock_production,
                request_ttl_hours: n,
              });
            }}
            onKeyDown={(e) => {
              if (e.key !== "Escape") return;
              save.reset();
              setHours(String(current));
            }}
          >
            <label className="flex items-center gap-2">
              Expire after
              <input
                type="number"
                min={TTL_MIN}
                max={TTL_MAX}
                value={hours}
                onChange={(e) => setHours(e.target.value)}
                aria-invalid={!valid}
                className={`field w-20 py-[5px] font-mono ${valid ? "" : "border-fail"}`}
              />
              hours
            </label>
            {hours !== String(current) && (
              <Button
                small
                primary
                type="submit"
                title={`dock org locks --request-ttl ${n}h`}
                disabled={save.isPending}
              >
                Save
              </Button>
            )}
            {hours !== String(current) && (
              <Button
                small
                onClick={() => {
                  save.reset();
                  setHours(String(current));
                }}
              >
                Cancel
              </Button>
            )}
            {!valid && (
              <span className="text-xs text-fail">
                {TTL_MIN} to {TTL_MAX} hours
              </span>
            )}
            <Saved
              ok={
                save.isSuccess &&
                save.variables?.request_ttl_hours !== undefined &&
                hours === String(current)
              }
            />
          </form>
        </dd>
      </dl>
      <ErrorText error={save.error} />
    </section>
  );
}

function RequireTwoFactor({ on, admin }: { on: boolean; admin: boolean }) {
  const set = useSetOrgTwoFactor();
  const [asking, setAsking] = useState(false);
  if (!admin) {
    return on ? "Two-factor sign-in required" : "Password alone is enough";
  }
  return (
    <span className="flex flex-col gap-1 whitespace-normal">
      <span className="flex flex-wrap items-center gap-2">
        <CliHint
          cli={`dock org two-factor ${on ? "off" : "on"}`}
          className="act"
        >
          <Check
            label="Require two-factor sign-in"
            checked={on}
            disabled={set.isPending}
            onChange={(require) =>
              require ? setAsking(true) : set.mutate(false)
            }
          />
        </CliHint>
        <Saved ok={set.isSuccess} />
      </span>
      {asking && (
        <Confirm
          action="Require two-factor sign-in"
          cli="dock org two-factor on"
          pending={set.isPending}
          error={set.error}
          onConfirm={() =>
            set.mutate(true, { onSuccess: () => setAsking(false) })
          }
          onCancel={() => setAsking(false)}
        >
          Members who signed in without a second factor can't act in this
          organization until they add one in their account. API tokens keep
          working.
        </Confirm>
      )}
      <span className="text-xs text-mut">
        Members who signed in without a second factor can't act here until they
        add one. API tokens are not affected.
      </span>
      <ErrorText error={set.error} />
    </span>
  );
}

function useGone() {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  return async () => {
    setOrg(undefined);
    queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== "orgs" });
    await navigate({ to: "/" });
  };
}

function DangerRow({
  title,
  note,
  children,
}: {
  title: string;
  note: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex items-center gap-x-6 border-b border-soft py-3">
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="font-medium">{title}</span>
        <span className="text-mut">{note}</span>
      </div>
      <div className="flex-none">{children}</div>
    </div>
  );
}

function Leave({ name, admin }: { name: string; admin: boolean }) {
  const leave = useLeaveOrg();
  const gone = useGone();
  const [asking, setAsking] = useState(false);
  const admins = useQuery({
    ...orgQueries.members(),
    enabled: admin,
    select: (members) => members.filter((m) => m.role === "admin").length,
  }).data;
  const last = admin && admins === 1;
  return (
    <DangerRow
      title={`Leave ${name}`}
      note={
        last
          ? "You're its only admin. Make someone else admin first."
          : "You lose access to its projects. An admin can invite you again."
      }
    >
      <Act danger small disabled={last} onClick={() => setAsking(true)}>
        Leave
      </Act>
      {asking && (
        <Confirm
          action={`Leave ${name}`}
          pending={leave.isPending}
          error={leave.error}
          onConfirm={() => leave.mutate(undefined, { onSuccess: gone })}
          onCancel={() => setAsking(false)}
        >
          You lose access to its projects right away. An admin can invite you
          again.
        </Confirm>
      )}
    </DangerRow>
  );
}

function Delete({ name, slug }: { name: string; slug: string }) {
  const remove = useDeleteOrg();
  const gone = useGone();
  const [asking, setAsking] = useState(false);
  const live = useQuery(queries.projects()).data;
  const archived = useQuery(queries.archivedProjects()).data;
  const known = live !== undefined && archived !== undefined;
  const count = (live?.length ?? 0) + (archived?.length ?? 0);
  const reason = !known
    ? "Checking its projects…"
    : count > 0
      ? `Delete its ${plural(count, "project")} first${archived?.length ? ` (${archived.length} archived)` : ""}. Its members, invites, variables and tokens go with it.`
      : undefined;
  return (
    <DangerRow
      title={`Delete ${name}`}
      note={
        reason ??
        "Its members, invites, variables and tokens are deleted with it."
      }
    >
      <Act
        danger
        small
        cli="dock org delete"
        disabled={!!reason}
        onClick={() => setAsking(true)}
      >
        Delete organization
      </Act>
      {asking && (
        <Confirm
          danger
          action={`Delete ${name}`}
          typed={slug}
          cli="dock org delete"
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(undefined, { onSuccess: gone })}
          onCancel={() => setAsking(false)}
        >
          Its members, invites, variables and tokens are deleted. This can't be
          undone. Its activity stays.
        </Confirm>
      )}
    </DangerRow>
  );
}
