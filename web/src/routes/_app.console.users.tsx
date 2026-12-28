import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import { memo, type ReactNode, useState } from "react";
import {
  useCreateUser,
  useDeleteUser,
  useResetPassword,
  useSetUserDisabled,
} from "../data/mutations";
import { useSession } from "../data/queries";
import type { Scope } from "../data/types";
import { AccessDiff } from "../features/console/AccessDiff";
import {
  type Account,
  accountsQuery,
  type PlatformRoleChoice,
  useAccounts,
  useSetPlatformRole,
} from "../features/console/accounts";
import { ConsoleTabs } from "../features/console/ConsoleTabs";
import {
  platformSecurityQuery,
  useSetPlatformSecurity,
} from "../features/console/security";
import {
  autofocus,
  Field,
  Fields,
  Footer,
  Group,
  invalid,
  Saved,
  useValidation,
} from "../features/create/form";
import { PersonCell, TwoFactorState } from "../features/org/people";
import { consoleOrgsQuery, useConsoleOrgs } from "../features/orgs/data";
import { useShortcuts } from "../shell/keys";
import { CliHint } from "../ui/CliHint";
import { Dialog } from "../ui/Dialog";
import { day } from "../ui/format";
import {
  Act,
  Button,
  Check,
  Confirm,
  CopyButton,
  ErrorText,
  Glyph,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Page,
  PageBar,
  Panel,
} from "../ui/kit";
import { notify } from "../ui/notice";
import { shellQuote } from "../ui/shellQuote";

// User accounts, the platform's (ADR 0062): every account, the orgs it
// belongs to and owns, and who operates the platform. Roles in an org are
// that org's own (its Members page). Nobody can disable, delete or reset
// themselves here.
export const Route = createFileRoute("/_app/console/users")({
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(accountsQuery()),
      queryClient.ensureQueryData(consoleOrgsQuery()),
      queryClient.ensureQueryData(platformSecurityQuery()),
    ]),
  component: Tabbed,
});

function Tabbed() {
  return (
    <ConsoleTabs>
      <Users />
    </ConsoleTabs>
  );
}

type Reset = { email: string; password: string };

function Users() {
  const users = useAccounts();
  const me = useSession();
  const [reset, setReset] = useState<Reset>();
  const [adding, setAdding] = useState(false);
  useShortcuts([{ key: "n", label: "add user", run: () => setAdding(true) }]);

  return (
    <>
      <PageBar
        title="Users"
        actions={
          <Button primary onClick={() => setAdding(true)}>
            Add user <kbd>N</kbd>
          </Button>
        }
      />
      <Page>
        {adding && <AddUser onClose={() => setAdding(false)} />}
        {reset && (
          <section
            aria-labelledby="new-password"
            className="flex flex-col gap-2.5 rounded-panel border border-ok-edge bg-ok-bg/30 p-4"
          >
            <h2 id="new-password" className="font-semibold">
              <span className="text-ok">✓</span> New password for{" "}
              <span className="font-mono font-medium">{reset.email}</span>
            </h2>
            <p>
              <b className="font-semibold">Copy it now.</b>{" "}
              <span className="text-mut">
                It is shown only this once. Their sessions ended; they sign in
                with it next.
              </span>
            </p>
            <div className="flex flex-wrap items-center gap-2.5 rounded-ctl border border-line bg-side px-3 py-2.5">
              <code className="min-w-0 flex-1 overflow-x-auto font-mono whitespace-nowrap">
                {reset.password}
              </code>
              <CopyButton text={reset.password} primary />
            </div>
            <div>
              <Button small onClick={() => setReset(undefined)}>
                I've passed it on
              </Button>
            </div>
          </section>
        )}
        <Panel className="@container">
          <table>
            <thead>
              <tr>
                <th>Person</th>
                <th className="w-1/3 @max-[600px]:hidden">Organizations</th>
                <th className="@max-[600px]:hidden">Status</th>
                <th
                  className="@max-[760px]:hidden"
                  title="Whether they sign in with a second factor"
                >
                  Two-factor
                </th>
                <th className="@max-[860px]:hidden">Added</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {users.map((u) => (
                <UserRow
                  key={u.id}
                  user={u}
                  you={me?.email === u.email}
                  onReset={setReset}
                />
              ))}
            </tbody>
          </table>
        </Panel>
        <OperatorsTwoFactor />
        <AccessDiff />
      </Page>
    </>
  );
}

/**
 * The platform's sign-in policy (ADR 0057): whether operators run the
 * platform only after signing in with a second factor.
 */
function OperatorsTwoFactor() {
  const { operators_two_factor: on } = useSuspenseQuery(
    platformSecurityQuery(),
  ).data;
  const set = useSetPlatformSecurity();
  return (
    <div className="flex flex-col gap-1">
      <span className="flex flex-wrap items-center gap-2">
        <CliHint
          cli={`dock security operators-two-factor ${on ? "off" : "on"}`}
          className="act"
        >
          <Check
            label="Require two-factor for the console"
            checked={on}
            disabled={set.isPending}
            onChange={(require) => set.mutate(require)}
          />
        </CliHint>
        <Saved ok={set.isSuccess} />
      </span>
      <span className="text-xs text-mut">
        Without one, operators and platform viewers keep their organizations but
        not the console.
      </span>
      <ErrorText error={set.error} />
    </div>
  );
}

type Asking = "disable" | "delete" | "reset" | PlatformRoleChoice | null;

const UserRow = memo(function UserRow({
  user: u,
  you,
  onReset,
}: {
  user: Account;
  you: boolean;
  onReset: (reset: Reset) => void;
}) {
  const setRole = useSetPlatformRole();
  const role = u.platform_role;
  const setDisabled = useSetUserDisabled();
  const remove = useDeleteUser();
  const resetPassword = useResetPassword();
  const [asking, setAsking] = useState<Asking>(null);
  const [password, setPassword] = useState("");
  const disabled = !!u.disabled_at;
  const close = () => {
    setDisabled.reset();
    remove.reset();
    resetPassword.reset();
    setPassword("");
    setAsking(null);
  };
  const sessions = "Their sessions end now.";
  const tokens =
    "Their dock login tokens are revoked; tokens they created by hand keep working until revoked in their organization's Tokens.";

  // Giving or taking away a platform role (ADR 0080), confirmed.
  const roleConfirm = (next: PlatformRoleChoice) => (
    <Confirm
      danger={next === "none" || (role === "operator" && next === "viewer")}
      action={
        next === "none" ? "Remove platform role" : `Make platform ${next}`
      }
      title={
        next === "none"
          ? `Take the console from ${u.email}?`
          : `Make ${u.email} a platform ${next}?`
      }
      cli={`dock user platform-role ${u.email} ${next}`}
      pending={setRole.isPending}
      error={setRole.error}
      onConfirm={() =>
        setRole.mutate({ id: u.id, role: next }, { onSuccess: close })
      }
      onCancel={close}
    >
      {next === "operator"
        ? "They run this console too: servers, users, every organization's administration, backups and updates, with their platform login. Their organizations' content stays theirs to join."
        : next === "viewer"
          ? "They read this console (servers, organizations, settings, alerts) and change nothing."
          : "They keep their organizations, but no longer see or run the console."}
    </Confirm>
  );
  const confirms: Record<Exclude<Asking, null>, ReactNode> = {
    disable: (
      <Confirm
        danger
        action={`Disable ${u.name}`}
        cli={`dock user disable ${u.email}`}
        pending={setDisabled.isPending}
        error={setDisabled.error}
        onConfirm={() =>
          setDisabled.mutate(
            { id: u.id, disabled: true },
            {
              onSuccess: () => {
                close();
                notify(`${u.name} disabled`);
              },
            },
          )
        }
        onCancel={close}
      >
        <b>{u.email}</b> can't sign in. {sessions} {tokens} Enable them again
        any time.
      </Confirm>
    ),
    delete: (
      <Confirm
        danger
        action={`Delete ${u.name}`}
        cli={`dock user delete ${u.email}`}
        pending={remove.isPending}
        error={remove.error}
        onConfirm={() =>
          remove.mutate(u.id, {
            onSuccess: () => {
              close();
              notify(`${u.name} deleted`);
            },
          })
        }
        onCancel={close}
      >
        The account of <b>{u.email}</b> is gone and they can't sign in.{" "}
        {sessions} Their audit history stays. {tokens}
      </Confirm>
    ),
    operator: roleConfirm("operator"),
    viewer: roleConfirm("viewer"),
    none: roleConfirm("none"),
    reset: (
      <Confirm
        action="Reset password"
        title={`Reset the password of ${u.email}?`}
        cli={`dock user reset-password ${u.email}${password ? " --password …" : ""}`}
        pending={resetPassword.isPending}
        error={resetPassword.error}
        onConfirm={() =>
          resetPassword.mutate(
            { id: u.id, password },
            {
              onSuccess: (r) => {
                close();
                if (r.password)
                  onReset({ email: u.email, password: r.password });
              },
            },
          )
        }
        onCancel={close}
      >
        {password
          ? "They sign in with the one typed here."
          : "A new one is generated and shown once."}{" "}
        {sessions} Their dock login tokens are revoked.
        <input
          type="password"
          aria-label="New password, optional"
          placeholder="or type one, 12+ characters"
          autoComplete="new-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          className="field mt-2 block w-64 py-[5px]"
        />
      </Confirm>
    ),
  };

  return (
    <tr
      className={`*:align-middle ${disabled ? "text-faint" : "hover:bg-hover"}`}
    >
      <td className="py-2.5 @max-[600px]:w-full @max-[600px]:whitespace-normal">
        {asking && (
          <span className="whitespace-normal">{confirms[asking]}</span>
        )}
        <PersonCell name={u.name} email={u.email} you={you} />
        <span className="mt-0.5 block pl-[30px] text-xs text-mut @min-[600px]:hidden">
          {[
            disabled && `disabled ${u.disabled_at ? day(u.disabled_at) : ""}`,
            role && `platform ${role}`,
            ...(u.orgs ?? []).map(
              (o) =>
                `${o.org} ${o.role}${o.expires_at ? ", joined as operator" : ""}`,
            ),
          ]
            .filter(Boolean)
            .join(" · ") || "in no organization"}
        </span>
        {!u.two_factor && (
          <span className="block pl-[30px] text-xs text-mut @min-[760px]:hidden">
            no two-factor
          </span>
        )}
      </td>
      <td className="py-2.5 whitespace-normal @max-[600px]:hidden">
        {role && (
          <span className="block whitespace-nowrap text-warn">
            platform {role}
          </span>
        )}
        {(u.orgs ?? []).length === 0 && !role && (
          <span className="text-faint">none</span>
        )}
        {(u.orgs ?? []).map((o) => (
          <span key={o.org} className="block wrap-anywhere">
            <Link to="/console/orgs" search={{ org: o.org }}>
              {o.org}
            </Link>{" "}
            <span className="text-mut">
              {o.role}
              {o.expires_at && ", joined as operator"}
            </span>
          </span>
        ))}
      </td>
      <td className="py-2.5 @max-[600px]:hidden">
        {disabled && u.disabled_at ? (
          `disabled ${day(u.disabled_at)}`
        ) : (
          <span className="text-ok">
            <Glyph char="●" /> active
          </span>
        )}
      </td>
      <td className="py-2.5 @max-[760px]:hidden">
        <TwoFactorState on={u.two_factor} />
      </td>
      <td className="py-2.5 text-faint @max-[860px]:hidden">
        {day(u.created_at)}
      </td>
      <td className="py-1.5 text-right @min-[600px]:w-full">
        {you ? (
          <Link to="/account" className="btn sm no-underline">
            Your account
          </Link>
        ) : (
          <span className="inline-flex gap-2">
            {disabled && (
              <Act
                small
                cli={`dock user enable ${u.email}`}
                disabled={setDisabled.isPending}
                onClick={() =>
                  setDisabled.mutate(
                    { id: u.id, disabled: false },
                    { onSuccess: () => notify(`${u.name} enabled`) },
                  )
                }
              >
                Enable
              </Act>
            )}
            <MoreMenu label={`More for ${u.name}`}>
              {(close) => (
                <>
                  {(["operator", "viewer", "none"] as const)
                    .filter((next) => (role ?? "none") !== next)
                    .map((next) => (
                      <MoreItem
                        key={next}
                        close={close}
                        cli={`dock user platform-role ${u.email} ${next}`}
                        onClick={() => setAsking(next)}
                      >
                        {next === "none"
                          ? "Remove platform role…"
                          : `Make platform ${next}…`}
                      </MoreItem>
                    ))}
                  <MoreItem
                    close={close}
                    cli={`dock user reset-password ${u.email}`}
                    onClick={() => setAsking("reset")}
                  >
                    Reset password…
                  </MoreItem>
                  <MoreSeparator />
                  {!disabled && (
                    <MoreItem
                      close={close}
                      danger
                      cli={`dock user disable ${u.email}`}
                      onClick={() => setAsking("disable")}
                    >
                      Disable…
                    </MoreItem>
                  )}
                  <MoreItem
                    close={close}
                    danger
                    cli={`dock user delete ${u.email}`}
                    onClick={() => setAsking("delete")}
                  >
                    Delete…
                  </MoreItem>
                </>
              )}
            </MoreMenu>
          </span>
        )}
        {!asking && <ErrorText error={setDisabled.error} />}
      </td>
    </tr>
  );
});

const roles: Scope[] = ["read", "deploy", "admin"];

function AddUser({ onClose }: { onClose: () => void }) {
  const create = useCreateUser();
  const [email, setEmail] = useState("");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [role, setRole] = useState<Scope>("read");
  const [operator, setOperator] = useState(false);
  const orgs = useConsoleOrgs();
  const [org, setOrg] = useState(orgs[0]?.slug ?? "");
  const v = useValidation();
  const emailOk = /^[^\s@]+@[^\s@]+$/.test(email.trim());
  const errors = {
    email:
      v.required(!email.trim(), "Enter their email address.") ??
      v.required(!emailOk, "Enter an email address, like name@company.com."),
    name: v.required(!name.trim(), "Enter their name."),
    password:
      (password && password.length < 12
        ? "Use at least 12 characters."
        : undefined) ?? v.required(!password, "Enter a first password."),
  };
  return (
    <Dialog title="Add user" onClose={onClose}>
      <form
        ref={v.form}
        noValidate
        aria-label="Add user"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(emailOk && !!name.trim() && password.length >= 12)) {
            return;
          }
          create.mutate(
            {
              email: email.trim(),
              name: name.trim(),
              password,
              org,
              role,
              operator,
            },
            {
              onSuccess: () => {
                notify(`${name.trim()} added`);
                onClose();
              },
            },
          );
        }}
      >
        <Fields>
          <Field label="Email" error={errors.email}>
            <input
              ref={autofocus}
              type="email"
              placeholder="name@company.com"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              aria-invalid={!!errors.email}
              className={`field ${invalid(errors.email)}`}
            />
          </Field>
          <Field label="Name" error={errors.name}>
            <input
              placeholder="Ada Lovelace"
              value={name}
              onChange={(e) => setName(e.target.value)}
              aria-invalid={!!errors.name}
              className={`field ${invalid(errors.name)}`}
            />
          </Field>
          <Field
            label="Password"
            error={errors.password}
            note="12 characters or more. Pass it on yourself."
          >
            <input
              type="password"
              autoComplete="new-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              aria-invalid={!!errors.password}
              className={`field ${invalid(errors.password)}`}
            />
          </Field>
          <Field label="Organization">
            <select
              value={org}
              onChange={(e) => setOrg(e.target.value)}
              className="field"
            >
              {orgs.map((o) => (
                <option key={o.slug} value={o.slug}>
                  {o.slug}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Role there">
            <select
              value={role}
              onChange={(e) =>
                setRole(roles.find((r) => r === e.target.value) ?? "read")
              }
              className="field"
            >
              {roles.map((r) => (
                <option key={r}>{r}</option>
              ))}
            </select>
          </Field>
          <Group label="Console">
            <Check
              label="platform operator"
              checked={operator}
              onChange={setOperator}
            />
          </Group>
        </Fields>
        <Footer
          submit="Add user"
          pending={create.isPending}
          problem={v.problem(
            [
              !email.trim() && "an email",
              !name.trim() && "a name",
              !password && "a password",
            ],
            true,
          )}
          error={create.error}
          cli={[
            `dock user create --email ${shellQuote(email.trim() || "<email>")} --name ${shellQuote(name.trim() || "<name>")} --role ${role}${operator ? " --operator" : ""}${org ? ` --org ${shellQuote(org)}` : ""}`,
          ]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
