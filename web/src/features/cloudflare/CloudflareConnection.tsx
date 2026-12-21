import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type FormEvent,
  type ReactNode,
  useContext,
  useState,
} from "react";
import { ago, plural } from "../../ui/format";
import {
  Act,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  StateText,
} from "../../ui/kit";
import {
  Field,
  Fields,
  Footer,
  input,
  invalid,
  useValidation,
} from "../create/form";
import { useRetryDNS } from "../dns/data";
import {
  type Cloudflare,
  type CloudflareScope,
  redirectsQuery,
  useAddCloudflare,
  useRefreshCloudflare,
  useRemoveCloudflare,
  useRetryCloudflare,
  useUpdateCloudflare,
} from "./data";

// Cloudflare connections (ADR 0036): rows and the token form of the DNS
// page (features/dns/DnsPage.tsx), where Cloudflare is one provider.

export const Scope = createContext<CloudflareScope>("platform");

const flag = (scope: CloudflareScope) =>
  scope === "platform" ? " --platform" : "";

export const faint = <span className="text-faint">·</span>;

export function ZoneChange({
  change: c,
}: {
  change: Pick<Cloudflare, "zones_added" | "zones_dropped" | "domains_failed">;
}) {
  const added = c.zones_added ?? [];
  const dropped = c.zones_dropped ?? [];
  const failed = c.domains_failed ?? [];
  if (added.length + dropped.length === 0)
    return <div className="text-mut">zones unchanged</div>;
  return (
    <div className="text-mut">
      {added.length > 0 && `added ${added.join(", ")}`}
      {added.length > 0 && dropped.length > 0 && " · "}
      {dropped.length > 0 && `dropped ${dropped.join(", ")}`}
      {failed.length > 0 && (
        <div className="text-fail">
          no longer routed, no other connection has their zone:{" "}
          {failed.join(", ")}
        </div>
      )}
    </div>
  );
}

export function RetryFailed() {
  const cloudflare = useRetryCloudflare();
  const dns = useRetryDNS();
  const pending = cloudflare.isPending || dns.isPending;
  const retried =
    cloudflare.data && dns.data && cloudflare.data.retried + dns.data.retried;
  return (
    <>
      {retried !== undefined && (
        <span className="text-mut">
          {retried === 0 ? "nothing failed" : `retrying ${retried}`}
        </span>
      )}
      <ErrorText error={cloudflare.error ?? dns.error} />
      <Act
        cli="dock cloudflare retry && dock dns retry"
        disabled={pending}
        onClick={() => {
          cloudflare.mutate(undefined);
          dns.mutate(undefined);
        }}
      >
        Retry failed
      </Act>
    </>
  );
}

/**
 * A DNS connection's cells up to its actions, the same for every
 * provider; on a phone all of it sits under the name.
 */
export function ConnectionCells({
  name,
  provider,
  account,
  zones,
  change,
  usedFor,
  shared,
  status,
  reason,
  updated,
}: {
  name: string;
  provider: string;
  account?: string;
  zones: string[];
  change?: Pick<Cloudflare, "zones_added" | "zones_dropped" | "domains_failed">;
  usedFor?: string;
  shared: boolean;
  status: "ok" | "invalid";
  reason?: string;
  updated: { at: string; by: string };
}) {
  const scope = useContext(Scope);
  const state =
    status === "ok" ? (
      <StateText state={{ tone: "ok", glyph: "●", label: "working" }} />
    ) : (
      <>
        <StateText state={{ tone: "fail", glyph: "✕", label: "invalid" }} />{" "}
        <span className="text-mut">{reason}</span>
      </>
    );
  return (
    <>
      <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
        <span className="font-mono">{name}</span>
        <span className="block text-2xs text-mut sm:hidden">
          {provider}
          {account && ` · ${account}`}
          {scope === "platform" && shared && " · shared"}
        </span>
        <span className="block text-2xs text-mut sm:hidden">
          {zones.length > 0 ? zones.join(", ") : "no zones"}
        </span>
        <span className="block text-2xs sm:hidden">
          {state}
          {change && <ZoneChange change={change} />}
        </span>
      </td>
      <td className="py-2 max-sm:hidden">
        {provider}
        {account && <div className="text-xs text-mut">{account}</div>}
      </td>
      <td className="py-2 font-mono whitespace-normal max-sm:hidden">
        {zones.length > 0 ? zones.join(", ") : faint}
        {change && (
          <div className="font-sans">
            <ZoneChange change={change} />
          </div>
        )}
      </td>
      <td className="py-2 whitespace-normal max-sm:hidden">
        {usedFor ?? faint}
      </td>
      {scope === "platform" && (
        <td className="py-2 max-sm:hidden">
          {shared ? "yes" : <span className="text-mut">no</span>}
        </td>
      )}
      <td
        className={`py-2 whitespace-normal max-sm:hidden ${reason ? "min-w-52" : ""}`}
      >
        {state}
      </td>
      <td className="py-2 text-mut max-sm:hidden">
        {ago(updated.at)}
        <div className="text-xs">{updated.by}</div>
      </td>
    </>
  );
}

/** The menu's line that shares a platform connection's zones, or stops. */
export function ShareItem({
  close,
  shared,
  cli,
  disabled,
  onChange,
}: {
  close: () => void;
  shared: boolean;
  cli: string;
  disabled: boolean;
  onChange: (shared: boolean) => void;
}) {
  return (
    <MoreItem
      close={close}
      cli={cli}
      disabled={disabled}
      onClick={() => onChange(!shared)}
    >
      {shared
        ? "Stop sharing with organizations"
        : "Let organizations use its zones"}
    </MoreItem>
  );
}

export function ConnectionRow({
  connection: c,
  saved,
  onEdit,
}: {
  connection: Cloudflare;
  saved?: Cloudflare;
  onEdit: () => void;
}) {
  const scope = useContext(Scope);
  const refresh = useRefreshCloudflare(scope);
  const remove = useRemoveCloudflare(scope);
  const update = useUpdateCloudflare(scope);
  const [confirming, setConfirming] = useState<"remove" | "force">();
  const redirects = (useQuery(redirectsQuery(scope)).data ?? []).filter(
    (r) => r.connection === c.name,
  );
  const tunnels = c.used_by ?? [];
  const change =
    refresh.data &&
    (!saved ||
      Date.parse(refresh.data.updated_at) >= Date.parse(saved.updated_at))
      ? refresh.data
      : saved;
  return (
    <tr className="*:align-middle hover:bg-hover">
      <ConnectionCells
        name={c.name}
        provider="Cloudflare"
        account={c.account_name || c.account_id}
        zones={c.zones ?? []}
        change={change}
        usedFor={
          tunnels.length > 0
            ? `${tunnels.length === 1 ? "tunnel" : "tunnels"} of ${tunnels.join(", ")}`
            : undefined
        }
        shared={c.shared}
        status={c.status}
        reason={c.status_reason}
        updated={{ at: c.updated_at, by: c.updated_by }}
      />
      <td className="py-1.5 text-right sm:w-full">
        <span className="inline-flex items-center gap-2">
          <ErrorText error={refresh.error ?? update.error} />
          <Act
            small
            cli={`dock cloudflare refresh ${c.name}${flag(scope)}`}
            disabled={refresh.isPending}
            onClick={() => refresh.mutate(c.name)}
          >
            {refresh.isPending ? "Refreshing…" : "Refresh zones"}
          </Act>
          <MoreMenu label={`More for ${c.name}`}>
            {(close) => (
              <>
                <MoreItem close={close} onClick={onEdit}>
                  Change token…
                </MoreItem>
                {scope === "platform" && (
                  <ShareItem
                    close={close}
                    shared={c.shared}
                    cli={`dock cloudflare set ${c.name} --platform --shared=${!c.shared}`}
                    disabled={update.isPending}
                    onChange={(shared) =>
                      update.mutate({ name: c.name, change: { shared } })
                    }
                  />
                )}
                <MoreSeparator />
                <MoreItem
                  close={close}
                  danger
                  disabled={tunnels.length > 0}
                  onClick={() => setConfirming("remove")}
                >
                  {tunnels.length > 0
                    ? `Remove (${tunnels[0]}'s tunnel uses it)`
                    : "Remove…"}
                </MoreItem>
              </>
            )}
          </MoreMenu>
          {confirming === "remove" && redirects.length === 0 && (
            <Confirm
              danger
              action={`Remove ${c.name}`}
              cli={`dock cloudflare remove ${c.name}${flag(scope)}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(
                  { name: c.name },
                  { onSuccess: () => setConfirming(undefined) },
                )
              }
              onCancel={() => {
                remove.reset();
                setConfirming(undefined);
              }}
            >
              Dock forgets this Cloudflare token. Its domains move to another
              connection that has their zone; DNS records of the rest stay in
              Cloudflare.
            </Confirm>
          )}
          {confirming === "remove" && redirects.length > 0 && (
            <Confirm
              danger
              title={`Remove ${c.name}?`}
              action="Force remove"
              onConfirm={() => setConfirming("force")}
              onCancel={() => setConfirming(undefined)}
            >
              It has {plural(redirects.length, "redirect")}. Remove them first,
              or force remove to take them out of Cloudflare with it.
              <ul className="mt-2 flex max-h-[240px] flex-col overflow-y-auto font-mono text-xs">
                {redirects.map((r) => (
                  <li
                    key={r.hostname}
                    className="truncate border-b border-soft py-1"
                  >
                    {r.hostname} <span className="text-faint">→</span>{" "}
                    <span className="text-sec">{r.target}</span>
                  </li>
                ))}
              </ul>
            </Confirm>
          )}
          {confirming === "force" && (
            <Confirm
              danger
              typed={c.name}
              title={`Force remove ${c.name}?`}
              action="Remove with redirects"
              cli={`dock cloudflare remove ${c.name} --force${flag(scope)}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(
                  { name: c.name, force: true },
                  { onSuccess: () => setConfirming(undefined) },
                )
              }
              onCancel={() => {
                remove.reset();
                setConfirming(undefined);
              }}
            >
              Dock deletes its {plural(redirects.length, "redirect")} in
              Cloudflare, then forgets the token. The hostnames stop
              redirecting.
            </Confirm>
          )}
        </span>
      </td>
    </tr>
  );
}

/** Adds a Cloudflare connection, or gives one a new token; goes in a Dialog. */
export function TokenForm({
  connection,
  provider,
  onSaved,
  onClose,
}: {
  connection?: Cloudflare;
  /** The provider choice of a new connection, its first field. */
  provider?: ReactNode;
  onSaved?: (saved: Cloudflare) => void;
  onClose: () => void;
}) {
  const scope = useContext(Scope);
  const add = useAddCloudflare(scope);
  const update = useUpdateCloudflare(scope);
  const [name, setName] = useState(connection?.name ?? "");
  const [token, setToken] = useState("");
  const [account, setAccount] = useState("");
  const pending = add.isPending || update.isPending;
  const v = useValidation();
  const nameError = v.required(
    !connection && !name.trim(),
    "Name the connection, like home.",
  );
  const tokenError = v.required(!token.trim(), "Paste the API token.");

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!v.check((!!connection || !!name.trim()) && !!token.trim())) return;
    const acct = account.trim();
    if (!connection) {
      add.mutate(
        {
          name: name.trim(),
          token: token.trim(),
          ...(acct && { account_id: acct }),
        },
        { onSuccess: onClose },
      );
      return;
    }
    update.mutate(
      {
        name: connection.name,
        change: { token: token.trim(), ...(acct && { account_id: acct }) },
      },
      {
        onSuccess: (saved) => {
          onSaved?.(saved);
          onClose();
        },
      },
    );
  };

  const cli = connection
    ? `printf %s "$TOKEN" | dock cloudflare set ${connection.name} --token-stdin${flag(scope)}`
    : `printf %s "$TOKEN" | dock cloudflare add ${name.trim() || "<name>"} --token-stdin${account.trim() ? ` --account-id ${account.trim()}` : ""}${flag(scope)}`;
  return (
    <form
      ref={v.form}
      aria-label={
        connection ? `New token for ${connection.name}` : "Add connection"
      }
      className="flex flex-col gap-4"
      onSubmit={submit}
    >
      <Fields>
        {provider}
        {!connection && (
          <Field label="Name" error={nameError}>
            <input
              data-autofocus
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="home"
              spellCheck={false}
              aria-invalid={!!nameError}
              className={`${input} ${invalid(nameError)}`}
            />
          </Field>
        )}
        <Field
          label="API token"
          error={tokenError}
          note="Needs Account › Cloudflare Tunnel › Edit, and Zone › DNS › Edit and Zone › Zone › Read on the zones domains may come from. Redirects also need Zone › Dynamic URL Redirects › Edit."
        >
          <input
            type="password"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            autoComplete="new-password"
            aria-invalid={!!tokenError}
            className={`${input} ${invalid(tokenError)}`}
          />
        </Field>
        <Field
          label="Account ID"
          note="Only when the token reaches several accounts."
        >
          <input
            value={account}
            onChange={(e) => setAccount(e.target.value)}
            placeholder={connection?.account_id ?? "optional"}
            className={input}
          />
        </Field>
      </Fields>
      <p className="text-xs text-mut">
        Dock only edits records and rules it made, and never points DNS at an
        IP.
      </p>
      <Footer
        submit={
          pending
            ? "Checking the token…"
            : connection
              ? "Save token"
              : "Add connection"
        }
        pending={pending}
        problem={v.problem([
          !connection && !name.trim() && "a name",
          !token.trim() && "a token",
        ])}
        error={add.error ?? update.error}
        cli={[cli]}
        onClose={onClose}
      />
    </form>
  );
}
