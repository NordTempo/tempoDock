import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, Suspense, useState } from "react";
import { api, done } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { useIsAdmin, useOrgs, useSession } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { Dialog } from "../../ui/Dialog";
import {
  Act,
  Button,
  Check,
  ErrorText,
  Page,
  PageBar,
  SectionHead,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import { AccessView } from "../access/AccessView";
import { ShadowNote } from "../access/ShadowNote";
import { Footer, Saved, useValidation } from "../create/form";
import { roleNote } from "../org/data";
import { useOwnTokens } from "../tokens/data";
import { TokenTable } from "../tokens/TokenTable";
import { AgentSettings } from "./AgentSettings";
import { useSetMyEmail, useUpdateName } from "./actions";
import { myEmailQuery } from "./data";
import { TwoFactorSection } from "./TwoFactorSection";

const MIN_PASSWORD = 12;

const useChangePassword = () =>
  useAction(
    (req: components["schemas"]["ChangePasswordRequest"]) =>
      done(api.POST("/api/v1/me/password", { body: req })),
    () => [["audit"]],
  );

export function AccountPage() {
  const me = useSession();
  const orgs = useOrgs();
  if (!me) return null;
  return (
    <>
      <PageBar title="Account" />
      <Page>
        <dl className="props">
          <dt>Name</dt>
          <dd>
            {me.kind === "user" ? (
              <NameField name={me.display_name ?? ""} />
            ) : (
              me.name
            )}
          </dd>
          {me.email && (
            <>
              <dt>Email</dt>
              <dd>{me.email}</dd>
            </>
          )}
          {me.kind === "user" && (
            <>
              <dt>Password</dt>
              <dd>
                <ChangePassword />
              </dd>
              <EmailRow />
            </>
          )}
          {me.org && (
            <>
              <dt>Organization</dt>
              <dd>{orgs.find((o) => o.slug === me.org)?.name ?? me.org}</dd>
            </>
          )}
          {me.scope && (
            <>
              <dt>Role</dt>
              <dd>
                <b className="font-medium">{me.scope}</b>{" "}
                <span className="text-mut">{roleNote[me.scope]}</span>
              </dd>
            </>
          )}
          {me.kind === "user" && (
            <>
              <dt>This sign-in</dt>
              <dd>{me.sso_label ?? "password"}</dd>
            </>
          )}
          {me.platform && (
            <>
              <dt>Platform</dt>
              <dd>
                <b className="font-medium">{me.platform}</b>{" "}
                <span className="text-mut">
                  {me.platform === "operator"
                    ? "Runs servers, backups and accounts in the console."
                    : "Reads the console."}{" "}
                  From the CLI: <code>dock login --platform</code>.
                </span>
              </dd>
            </>
          )}
          {me.project && (
            <>
              <dt>Limited to</dt>
              <dd className="font-mono">
                {me.project}
                {me.environment && `/${me.environment}`}
              </dd>
            </>
          )}
        </dl>
        {me.kind === "user" ? (
          <>
            <TwoFactorSection />
            <OwnTokens />
            <MyAgents />
            <MyAccess />
          </>
        ) : (
          <p className="text-mut">
            This session is a token; tokens have no password.
          </p>
        )}
        <p className="font-mono text-2xs text-mut">
          dock whoami · dock can · dock agent settings · dock me password · dock
          me two-factor · dock me email · dock token list --mine
        </p>
      </Page>
    </>
  );
}

function NameField({ name }: { name: string }) {
  const update = useUpdateName();
  const [value, setValue] = useState(name);
  const next = value.trim();
  const changed = next !== name;
  return (
    <form
      className="flex flex-wrap items-center gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        if (changed && next) update.mutate(next);
      }}
    >
      <input
        aria-label="Name"
        value={value}
        onChange={(e) => {
          setValue(e.target.value);
          update.reset();
        }}
        maxLength={64}
        autoComplete="name"
        className="field w-[260px] py-[5px]"
      />
      {changed && (
        <Act
          small
          primary
          type="submit"
          cli={`dock me name "${next || "<name>"}"`}
          disabled={!next || update.isPending}
        >
          Save
        </Act>
      )}
      <Saved ok={update.isSuccess && !changed} />
      <ErrorText error={update.error} />
    </form>
  );
}

/**
 * What the caller may do in the current organization, from their groups
 * and one-off grants (ADR 0080): the members page's view of them.
 */
function MyAccess() {
  const org = useOrg();
  const name = useOrgs().find((o) => o.slug === org)?.name ?? org;
  return (
    <section aria-labelledby="my-access" className="flex flex-col gap-3">
      <SectionHead id="my-access">Your access in {name}</SectionHead>
      <ShadowNote />
      <Suspense fallback={<p className="text-faint">Loading</p>}>
        <AccessView who="" />
      </Suspense>
    </section>
  );
}

/**
 * What the caller's agents may use of their access here (ADR 0080):
 * their `dock login` tokens, all at once or one narrowed.
 */
function MyAgents() {
  return (
    <section aria-labelledby="my-agents" className="flex flex-col gap-3">
      <SectionHead id="my-agents">What your agents may do</SectionHead>
      <Suspense fallback={<p className="text-faint">Loading</p>}>
        <AgentSettings />
      </Suspense>
    </section>
  );
}

function OwnTokens() {
  const tokens = useOwnTokens();
  const admin = useIsAdmin();
  const org = useOrg();
  return (
    <section aria-labelledby="own-tokens" className="flex flex-col gap-3">
      <SectionHead id="own-tokens">Your tokens</SectionHead>
      <TokenTable tokens={tokens} mine />
      {admin && (
        <p className="text-mut">
          Create tokens for agents, CI and scripts in{" "}
          <Link to="/$org/settings/tokens" params={{ org }}>
            the organization's tokens
          </Link>
          .
        </p>
      )}
    </section>
  );
}

function EmailRow() {
  const mine = useQuery(myEmailQuery()).data;
  const set = useSetMyEmail();
  if (!mine) return null;
  return (
    <>
      <dt>Emails</dt>
      <dd>
        <span className="flex flex-wrap items-center gap-2">
          <Check
            label="When an access request waits for me to decide"
            title={`dock me email access-requests ${mine.access_requests ? "off" : "on"}`}
            checked={mine.access_requests}
            disabled={set.isPending}
            onChange={(access_requests) => set.mutate({ access_requests })}
          />
          <Saved ok={set.isSuccess} />
        </span>
        <span className="block text-xs text-mut">
          Security notices about your sign-in always come.
        </span>
        <ErrorText error={set.error} />
      </dd>
    </>
  );
}

function ChangePassword() {
  const [open, setOpen] = useState(false);
  const [ended, setEnded] = useState(false);
  return (
    <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
      <Button small onClick={() => setOpen(true)}>
        Change password
      </Button>
      {ended && (
        <span className="text-mut">
          Your other sessions and <code>dock login</code> tokens ended; log in
          to the CLI again.
        </span>
      )}
      {open && (
        <PasswordDialog
          onDone={() => {
            setOpen(false);
            setEnded(true);
            notify("Changed your password");
          }}
          onClose={() => setOpen(false)}
        />
      )}
    </span>
  );
}

function PasswordDialog({
  onDone,
  onClose,
}: {
  onDone: () => void;
  onClose: () => void;
}) {
  const change = useChangePassword();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [again, setAgain] = useState("");
  const v = useValidation();
  const short = next.length > 0 && next.length < MIN_PASSWORD;
  const mismatch = again.length > 0 && again !== next;
  const currentError = v.required(!current, "Enter your current password.");
  const nextError =
    (short ? `Use at least ${MIN_PASSWORD} characters.` : undefined) ??
    v.required(!next, "Enter a new password.");
  const againError =
    (mismatch ? "Doesn't match the new password." : undefined) ??
    v.required(!again && !!next, "Type the new password again.");
  const ready = !!current && next.length >= MIN_PASSWORD && again === next;
  const edit = (set: (value: string) => void) => (value: string) => {
    set(value);
    change.reset();
  };

  return (
    <Dialog title="Change password" onClose={onClose}>
      <form
        ref={v.form}
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (change.isPending || !v.check(ready)) return;
          change.mutate(
            { current_password: current, new_password: next },
            { onSuccess: onDone },
          );
        }}
      >
        <Password
          label="Current password"
          autoComplete="current-password"
          value={current}
          error={currentError}
          onChange={edit(setCurrent)}
        />
        <Password
          label="New password"
          note={`at least ${MIN_PASSWORD} characters`}
          value={next}
          error={nextError}
          onChange={edit(setNext)}
        />
        <Password
          label="New password again"
          value={again}
          error={againError}
          onChange={edit(setAgain)}
        />
        <p className="text-xs text-mut">
          Ends your other sessions and your <code>dock login</code> tokens.
        </p>
        <Footer
          className="mt-1"
          submit="Change password"
          pending={change.isPending}
          problem={v.problem(
            [!current && "your current password", !next && "a new password"],
            short || mismatch || (!!next && !again),
          )}
          error={change.error}
          cli={["dock me password"]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

function Password({
  label,
  note,
  value,
  error,
  onChange,
  autoComplete = "new-password",
}: {
  label: string;
  note?: ReactNode;
  value: string;
  error?: string;
  onChange: (value: string) => void;
  autoComplete?: string;
}) {
  return (
    <label className="flex flex-col gap-1.5">
      <span>
        {label} {note && <span className="text-xs text-faint">{note}</span>}
      </span>
      <input
        type="password"
        autoComplete={autoComplete}
        value={value}
        aria-invalid={!!error}
        onChange={(e) => onChange(e.target.value)}
        className={`field ${error ? "border-fail" : ""}`}
      />
      {error && (
        <span role="alert" className="text-xs text-fail">
          {error}
        </span>
      )}
    </label>
  );
}
