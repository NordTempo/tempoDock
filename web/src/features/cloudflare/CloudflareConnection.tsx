import { useQuery } from "@tanstack/react-query";
import { createContext, type FormEvent, useContext, useState } from "react";
import { ago } from "../../ui/format";
import { Act, Button, Confirm, ErrorText, StateText } from "../../ui/kit";
import { useValidation } from "../create/form";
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
  const zones = c.zones ?? [];
  const tunnels = c.used_by ?? [];
  const change =
    refresh.data &&
    (!saved ||
      Date.parse(refresh.data.updated_at) >= Date.parse(saved.updated_at))
      ? refresh.data
      : saved;
  return (
    <tr>
      <td className="py-2 font-mono">{c.name}</td>
      <td className="py-2">Cloudflare</td>
      <td className="py-2">{c.account_name || c.account_id}</td>
      <td className="py-2 font-mono whitespace-normal">
        {zones.length > 0 ? zones.join(", ") : faint}
        {change && <ZoneChange change={change} />}
      </td>
      <td className="py-2">
        {tunnels.length > 0 ? `tunnels: ${tunnels.join(", ")}` : faint}
      </td>
      {scope === "platform" && (
        <td className="py-2">
          <Act
            small
            cli={`dock cloudflare set ${c.name} --platform --shared=${!c.shared}`}
            disabled={update.isPending}
            title="Shared: organizations may add domains from its zones"
            onClick={() =>
              update.mutate({ name: c.name, change: { shared: !c.shared } })
            }
          >
            {c.shared ? "Shared" : "Not shared"}
          </Act>
        </td>
      )}
      <td className="py-2 whitespace-normal">
        {c.status === "ok" ? (
          <StateText state={{ tone: "ok", glyph: "●", label: "working" }} />
        ) : (
          <>
            <StateText state={{ tone: "fail", glyph: "✕", label: "invalid" }} />{" "}
            <span className="text-mut">{c.status_reason}</span>
          </>
        )}
      </td>
      <td className="py-2 text-mut">
        {ago(c.updated_at)} · {c.updated_by}
      </td>
      <td className="w-full py-1.5 text-right">
        <span className="inline-flex items-center gap-3">
          <ErrorText error={refresh.error ?? update.error} />
          <Act
            small
            cli={`dock cloudflare refresh ${c.name}${flag(scope)}`}
            disabled={refresh.isPending}
            onClick={() => refresh.mutate(c.name)}
          >
            {refresh.isPending ? "Refreshing…" : "Refresh zones"}
          </Act>
          <Button small onClick={onEdit}>
            Change token
          </Button>
          <Button
            danger
            small
            disabled={tunnels.length > 0}
            reason="a server's tunnel uses it; to take zones off it, give it a token that reaches fewer with Change token"
            onClick={() => setConfirming("remove")}
          >
            Remove
          </Button>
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
              It has {redirects.length}{" "}
              {redirects.length === 1 ? "redirect" : "redirects"}. Remove them
              first, or force remove to take them out of Cloudflare with it.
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
              Dock deletes its {redirects.length}{" "}
              {redirects.length === 1 ? "redirect" : "redirects"} in Cloudflare,
              then forgets the token. The hostnames stop redirecting.
            </Confirm>
          )}
        </span>
      </td>
    </tr>
  );
}

export function TokenForm({
  connection,
  onSaved,
  onClose,
}: {
  connection?: Cloudflare;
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
      className="flex max-w-[760px] flex-col gap-3.5"
      onKeyDown={(e) => e.key === "Escape" && onClose()}
      onSubmit={submit}
    >
      <div className="flex flex-wrap gap-3">
        {!connection && (
          <label className="flex flex-[1_1_160px] flex-col gap-1.5">
            <span>Name</span>
            <input
              // biome-ignore lint/a11y/noAutofocus: the form opens on request
              autoFocus
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="home"
              aria-invalid={!!nameError}
              className={`field font-mono ${nameError ? "border-fail" : ""}`}
            />
            {nameError && (
              <span role="alert" className="text-xs text-fail">
                {nameError}
              </span>
            )}
          </label>
        )}
        <label className="flex flex-[3_1_320px] flex-col gap-1.5">
          <span>API token</span>
          <input
            type="password"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            autoComplete="new-password"
            aria-invalid={!!tokenError}
            className={`field font-mono ${tokenError ? "border-fail" : ""}`}
          />
          {tokenError && (
            <span role="alert" className="text-xs text-fail">
              {tokenError}
            </span>
          )}
        </label>
        <label className="flex flex-[1_1_200px] flex-col gap-1.5">
          <span>
            Account ID <span className="text-mut">optional</span>
          </span>
          <input
            value={account}
            onChange={(e) => setAccount(e.target.value)}
            placeholder={
              connection?.account_id ?? "if the token reaches several"
            }
            className="field font-mono"
          />
        </label>
      </div>
      <p className="text-mut">
        The token needs Account › Cloudflare Tunnel › Edit, and Zone › DNS ›
        Edit and Zone › Zone › Read on the zones domains may come from; for
        redirects, Zone › Dynamic URL Redirects › Edit too. Dock only edits
        records and rules it made, and never points DNS at an IP.
      </p>
      <ErrorText error={add.error ?? update.error} />
      <div className="flex items-center gap-2.5">
        <Act primary type="submit" cli={cli} disabled={pending}>
          {pending
            ? "Checking the token…"
            : connection
              ? "Save token"
              : "Add connection"}
        </Act>
        <Button onClick={onClose}>Cancel</Button>
        <span className="text-xs text-fail">
          {v.problem([
            !connection && !name.trim() && "a name",
            !token.trim() && "a token",
          ])}
        </span>
      </div>
    </form>
  );
}
