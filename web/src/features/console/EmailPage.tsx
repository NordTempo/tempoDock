import { useSuspenseQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useId, useState } from "react";
import { useShortcuts } from "../../shell/keys";
import { clock, day, plural } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  Glyph,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
} from "../../ui/kit";
import { Choice } from "../create/form";
import {
  type EmailDelivery,
  type EmailSettings,
  emailQuery,
  outboxQuery,
  useRemoveEmail,
  useSetEmail,
  useTestEmail,
} from "./email";

// The console's Email page (ADR 0079, `dock email`): a strip that says

type Security = NonNullable<EmailSettings["security"]>;

export function EmailPage() {
  const st = useSuspenseQuery(emailQuery()).data;
  const test = useTestEmail();
  const [turningOff, setTurningOff] = useState(false);
  const [resets, setResets] = useState(0);
  useShortcuts(
    st.configured
      ? [{ key: "t", label: "send a test email", run: () => test.mutate() }]
      : [],
  );
  return (
    <>
      <PageBar
        title="Email"
        actions={
          st.configured && (
            <>
              <Act
                cli="dock email test"
                disabled={test.isPending}
                onClick={() => test.mutate()}
              >
                Send test <kbd>T</kbd>
              </Act>
              <MoreMenu label="More for email">
                {(close) => (
                  <MoreItem
                    close={close}
                    danger
                    cli="dock email off"
                    onClick={() => setTurningOff(true)}
                  >
                    Turn off email…
                  </MoreItem>
                )}
              </MoreMenu>
            </>
          )
        }
      />
      <Page gap="gap-0">
        <Strip settings={st} />
        {test.data && !test.data.ok && (
          <p className="pt-3 text-fail">
            The test email to {test.data.to} failed: {test.data.error}
          </p>
        )}
        <ErrorText error={test.error} />
        <SettingsForm
          key={`${st.updated_at ?? "new"} ${resets}`}
          settings={st}
          onReset={() => setResets((n) => n + 1)}
        />
        {st.configured && <RecentMail />}
        {turningOff && (
          <TurnOff
            queued={st.status.queued}
            onDone={() => setTurningOff(false)}
          />
        )}
      </Page>
    </>
  );
}

function Strip({ settings: st }: { settings: EmailSettings }) {
  const s = st.status;
  const failing =
    !!s.last_error_at &&
    (!s.last_ok_at || Date.parse(s.last_error_at) > Date.parse(s.last_ok_at));
  let state: ReactNode;
  if (!st.configured) {
    state = (
      <span>
        <span className="mr-1 text-mut">
          <Glyph char="○" />
        </span>{" "}
        Not set up. Add a mail server and Dock sends invites, alerts and
        password resets.
      </span>
    );
  } else if (failing && s.last_error_at) {
    state = (
      <span className="text-fail">
        <span className="mr-1">
          <Glyph char="●" />
        </span>{" "}
        Failing since {when(s.last_error_at)}: {s.last_error}. Check the server
        and login below.
      </span>
    );
  } else if (s.last_ok_at) {
    state = (
      <span>
        <span className="mr-1 text-ok">
          <Glyph char="●" />
        </span>{" "}
        Working. Last mail sent {when(s.last_ok_at)}
      </span>
    );
  } else {
    state = (
      <span>
        <span className="mr-1 text-mut">
          <Glyph char="○" />
        </span>{" "}
        Nothing sent yet. Send a test to check the settings.
      </span>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-x-7 gap-y-2 border-b border-line pb-3.5">
      {state}
      {st.configured && (
        <>
          <span className="text-mut">
            {s.queued} waiting
            {s.queued > 0 && s.next_at && `, next try ${clock(s.next_at)}`}
          </span>
          <span className="text-mut">{s.failed_day} failed today</span>
        </>
      )}
    </div>
  );
}

function SettingsForm({
  settings: st,
  onReset,
}: {
  settings: EmailSettings;
  /** Puts the saved values back. */
  onReset: () => void;
}) {
  const save = useSetEmail();
  const [host, setHost] = useState(st.host ?? "");
  const [port, setPort] = useState(st.port ? String(st.port) : "");
  const [security, setSecurity] = useState<Security>(st.security ?? "starttls");
  const [username, setUsername] = useState(st.username ?? "");
  const [password, setPassword] = useState("");
  const [fromName, setFromName] = useState(st.from_name ?? "");
  const [from, setFrom] = useState(st.from ?? "");
  const [replyTo, setReplyTo] = useState(st.reply_to ?? "");
  const portNumber = port.trim() === "" ? 0 : Number(port);
  const ready =
    !!host.trim() &&
    !!from.trim() &&
    Number.isInteger(portNumber) &&
    portNumber >= 0 &&
    portNumber <= 65535;
  const dirty =
    host.trim() !== (st.host ?? "") ||
    portNumber !== (st.port ?? 0) ||
    security !== (st.security ?? "starttls") ||
    username.trim() !== (st.username ?? "") ||
    password !== "" ||
    fromName.trim() !== (st.from_name ?? "") ||
    from.trim() !== (st.from ?? "") ||
    replyTo.trim() !== (st.reply_to ?? "");
  const defaultPort = security === "tls" ? "465" : "587";
  return (
    <form
      aria-label="Email settings"
      className="flex flex-col"
      onSubmit={(e) => {
        e.preventDefault();
        if (!ready || save.isPending) return;
        save.mutate(
          {
            host: host.trim(),
            port: portNumber,
            security,
            username: username.trim(),
            ...(password && { password }),
            from: from.trim(),
            from_name: fromName.trim(),
            reply_to: replyTo.trim(),
          },
          { onSuccess: () => setPassword("") },
        );
      }}
    >
      <section className="flex flex-col gap-3 border-b border-line py-4">
        <h2 className="font-semibold">Server</h2>
        <div className="grid gap-3 sm:grid-cols-[minmax(0,2fr)_90px_minmax(0,1.4fr)]">
          <Field label="Host">
            {(id) => (
              <input
                id={id}
                value={host}
                onChange={(e) => setHost(e.target.value)}
                placeholder="smtp.example.com"
                className="field font-mono"
                required
              />
            )}
          </Field>
          <Field label="Port">
            {(id) => (
              <input
                id={id}
                value={port}
                inputMode="numeric"
                onChange={(e) => setPort(e.target.value)}
                placeholder={defaultPort}
                className="field font-mono"
              />
            )}
          </Field>
          <div className="flex min-w-0 flex-col items-start gap-1.5">
            <span className="text-xs text-mut">Security</span>
            <Choice
              label="Security"
              name="security"
              value={security}
              options={[
                ["starttls", "STARTTLS"],
                ["tls", "TLS"],
              ]}
              onChange={setSecurity}
            />
          </div>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Username">
            {(id) => (
              <input
                id={id}
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="none"
                autoComplete="off"
                className="field font-mono"
              />
            )}
          </Field>
          <Field label="Password">
            {(id) => (
              <input
                id={id}
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={st.password_set ? "Set. Type to replace" : "none"}
                autoComplete="new-password"
                disabled={!username.trim()}
                className="field font-mono"
              />
            )}
          </Field>
        </div>
      </section>
      <section className="flex flex-col gap-3 py-4">
        <h2 className="font-semibold">Sender</h2>
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label="From name">
            {(id) => (
              <input
                id={id}
                value={fromName}
                maxLength={64}
                onChange={(e) => setFromName(e.target.value)}
                placeholder="Tempo Dock"
                className="field"
              />
            )}
          </Field>
          <Field label="From address">
            {(id) => (
              <input
                id={id}
                type="email"
                value={from}
                onChange={(e) => setFrom(e.target.value)}
                placeholder="dock@example.com"
                className="field font-mono"
                required
              />
            )}
          </Field>
          <Field label="Reply-To">
            {(id) => (
              <input
                id={id}
                type="email"
                value={replyTo}
                onChange={(e) => setReplyTo(e.target.value)}
                placeholder="none"
                className="field font-mono"
              />
            )}
          </Field>
        </div>
        {st.links_url ? (
          <p className="text-xs text-faint">
            Links in mail open at{" "}
            <span className="font-mono">{st.links_url}</span> (
            <Link to="/console/address" className="text-inherit underline">
              Address
            </Link>
            ).
          </p>
        ) : (
          <p className="text-warn-text">
            <span className="text-warn">▲</span> Dock has no public address, so
            invites aren't emailed: their links would only open here.{" "}
            <Link to="/console/address" className="text-warn-text underline">
              Set a public address
            </Link>
          </p>
        )}
        <ErrorText error={save.error} />
        {(dirty || !st.configured) && (
          <div className="flex items-center gap-2">
            <button
              type="submit"
              className="btn pri"
              disabled={!ready || save.isPending}
              title={ready ? undefined : "add a host and a from address"}
            >
              {save.isPending ? "Saving…" : "Save"}
            </button>
            {dirty && <Button onClick={onReset}>Cancel</Button>}
          </div>
        )}
      </section>
    </form>
  );
}

function Field({
  label,
  children,
}: {
  label: string;
  children: (id: string) => ReactNode;
}) {
  const id = useId();
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <label htmlFor={id} className="text-xs text-mut">
        {label}
      </label>
      {children(id)}
    </div>
  );
}

function RecentMail() {
  const deliveries = useSuspenseQuery(outboxQuery()).data.deliveries ?? [];
  return (
    <section className="flex flex-col gap-3 border-t border-line py-4">
      <h2 className="font-semibold">Recent mail</h2>
      {deliveries.length === 0 ? (
        <p className="text-mut">No mail yet.</p>
      ) : (
        <Panel>
          <table>
            <thead>
              <tr>
                <th>Mail</th>
                <th className="max-sm:hidden">To</th>
                <th className="max-sm:hidden">Organization</th>
                <th className="max-sm:hidden sm:w-full">Result</th>
                <th className="text-right">When</th>
              </tr>
            </thead>
            <tbody>
              {deliveries.map((d) => (
                <tr key={d.id} className="hover:bg-hover">
                  <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
                    {kindName[d.kind]}
                    <span className="block text-xs text-mut sm:hidden">
                      {d.to}
                      {d.org && ` · ${d.org}`}
                    </span>
                    <span className="block text-xs sm:hidden">
                      <Result delivery={d} />
                    </span>
                  </td>
                  <td className="py-2 max-sm:hidden">{d.to}</td>
                  <td
                    className={`py-2 max-sm:hidden ${d.org ? "" : "text-faint"}`}
                  >
                    {d.org || "platform"}
                  </td>
                  <td className="py-2 whitespace-normal max-sm:hidden">
                    <Result delivery={d} />
                  </td>
                  <td className="py-2 text-right text-xs whitespace-nowrap text-mut tabular-nums">
                    {when(d.created_at)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
      )}
    </section>
  );
}

const kindName: Record<EmailDelivery["kind"], string> = {
  invite: "Invite",
  test: "Test",
  password_reset: "Password reset",
  security: "Security notice",
  alert: "Alert",
  access_request: "Access request",
};

function Result({ delivery: d }: { delivery: EmailDelivery }) {
  if (d.status === "sent") return <span className="text-ok">sent</span>;
  if (d.status === "failed")
    return <span className="text-fail">failed: {d.error}</span>;
  return (
    <span className="text-warn-text">
      {d.error
        ? `retrying${d.next_at ? ` at ${clock(d.next_at)}` : ""}: ${d.error}`
        : "sending"}
    </span>
  );
}

function TurnOff({ queued, onDone }: { queued: number; onDone: () => void }) {
  const remove = useRemoveEmail();
  return (
    <Confirm
      danger
      action="Turn off email"
      cli="dock email off"
      pending={remove.isPending}
      error={remove.error}
      onConfirm={() => remove.mutate(undefined, { onSuccess: onDone })}
      onCancel={onDone}
    >
      Dock stops sending mail; invites show their link to copy instead.
      {queued > 0 && ` The ${plural(queued, "mail")} waiting won't be sent.`}{" "}
      The settings, password included, are removed.
    </Confirm>
  );
}

function when(iso: string) {
  const sameDay = new Date(iso).toDateString() === new Date().toDateString();
  return sameDay ? clock(iso) : `${day(iso)} ${clock(iso)}`;
}
