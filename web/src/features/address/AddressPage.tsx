import { type ReactNode, useState } from "react";
import { ago, clock, day } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  CopyButton,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  PageBar,
  Panel,
  Prop,
  StateText,
} from "../../ui/kit";
import { domainState, type State } from "../../ui/status";
import { Saved } from "../create/form";
import {
  type Address,
  useAddress,
  useRemoveAddress,
  useRetryWildcards,
  useSetAddress,
  type Wildcard,
} from "./data";

// The console's Address page (mock A): Dock's public address, its status
// the way a domain's shows, the DNS record it needs, and the private
// address that always works (ADR 0029). Under it, the wildcard
// certificate of each base domain servers generate hostnames under (ADR
// 0090, mock B).

export function AddressPage() {
  const { data: address, refetch, isFetching } = useAddress();
  const [removing, setRemoving] = useState(false);
  const [removed, setRemoved] = useState(0);
  return (
    <>
      <PageBar
        title="Dock's address"
        actions={
          address.hostname && (
            <MoreMenu label="More for the address">
              {(close) => (
                <MoreItem
                  close={close}
                  danger
                  cli="dock address remove"
                  onClick={() => setRemoving(true)}
                >
                  Remove address…
                </MoreItem>
              )}
            </MoreMenu>
          )
        }
      />
      <Page>
        <dl className="props">
          <Prop label="Public address">
            <HostnameForm key={removed} address={address} />
          </Prop>
          {address.hostname && address.status && (
            <Prop label="Status">
              <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <StateText state={domainState({ status: address.status })} />
                {address.checked_at && (
                  <span className="text-mut">
                    checked {ago(address.checked_at)}
                  </span>
                )}
                {address.status !== "active" && (
                  <Act
                    small
                    cli="dock address"
                    disabled={isFetching}
                    onClick={() => refetch()}
                  >
                    Check again
                  </Act>
                )}
              </span>
              {address.status_reason && (
                <span
                  className={`block ${address.status === "error" ? "text-fail" : "text-mut"}`}
                >
                  {address.status_reason}
                </span>
              )}
            </Prop>
          )}
          {address.hostname && (
            <Prop label="DNS">
              <span className="font-mono wrap-anywhere">
                <DNS address={address} />
              </span>
            </Prop>
          )}
          <Prop label="Private address">
            <span className="font-mono wrap-anywhere">
              {address.private_url}
            </span>{" "}
            <span className="text-mut">always works</span>
          </Prop>
          {address.status === "active" && address.url && (
            <Prop label="From a terminal">
              <span className="flex flex-wrap items-center gap-2">
                <span className="min-w-0 font-mono wrap-anywhere">
                  dock login {address.url}
                </span>
                <CopyButton text={`dock login ${address.url}`} />
              </span>
            </Prop>
          )}
        </dl>
        {(address.wildcards ?? []).length > 0 && (
          <Wildcards wildcards={address.wildcards ?? []} />
        )}
      </Page>
      {removing && (
        <RemoveAddress
          address={address}
          onRemoved={() => setRemoved(removed + 1)}
          onClose={() => setRemoving(false)}
        />
      )}
    </>
  );
}

function RemoveAddress({
  address,
  onRemoved,
  onClose,
}: {
  address: Address;
  onRemoved: () => void;
  onClose: () => void;
}) {
  const remove = useRemoveAddress();
  return (
    <Confirm
      danger
      action={`Remove ${address.hostname}`}
      cli="dock address remove"
      pending={remove.isPending}
      error={remove.error}
      onConfirm={() =>
        remove.mutate(undefined, {
          onSuccess: () => {
            onRemoved();
            onClose();
          },
        })
      }
      onCancel={onClose}
    >
      Dock stops answering at <b>{address.hostname}</b>. Invite links and GitHub
      webhooks that use it stop working, and so do sessions and CLI logins
      there. Dock stays at {address.private_url}.
    </Confirm>
  );
}

function HostnameForm({ address }: { address: Address }) {
  const set = useSetAddress();
  const [draft, setDraft] = useState(address.hostname);
  const [empty, setEmpty] = useState(false);
  const hostname = draft.trim().toLowerCase();
  const changed = hostname !== address.hostname;
  return (
    <form
      className="flex flex-col gap-1"
      onSubmit={(e) => {
        e.preventDefault();
        if (!hostname) return setEmpty(true);
        set.mutate(hostname);
      }}
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !changed) return;
        setDraft(address.hostname);
        setEmpty(false);
        set.reset();
      }}
    >
      <span className="flex flex-wrap items-center gap-2">
        <input
          aria-label="Public address"
          placeholder="dock.example.com"
          value={draft}
          onChange={(e) => {
            setEmpty(false);
            set.reset();
            setDraft(e.target.value);
          }}
          spellCheck={false}
          className="field max-w-[420px] min-w-0 flex-[1_1_240px] py-[5px] font-mono"
        />
        {(changed || !address.hostname) && (
          <Act
            small
            primary
            type="submit"
            cli={`dock address set ${hostname || "<hostname>"}`}
            disabled={set.isPending}
          >
            Save
          </Act>
        )}
        {changed && address.hostname && (
          <Button
            small
            onClick={() => {
              setDraft(address.hostname);
              set.reset();
            }}
          >
            Cancel
          </Button>
        )}
        <Saved ok={set.isSuccess && !changed} />
      </span>
      {empty ? (
        <span role="alert" className="text-xs text-fail">
          Type the name Dock answers at, like dock.example.com.
        </span>
      ) : (
        <span className="text-xs text-mut">
          Needed for invite links and GitHub pushes.
        </span>
      )}
      <ErrorText error={set.error} />
    </form>
  );
}

function DNS({ address }: { address: Address }) {
  const records = address.dns_records ?? [];
  const resolved = address.resolved_ips ?? [];
  const ok =
    address.status === "active" || address.status === "issuing_certificate";
  return (
    <span className="flex flex-col gap-1">
      {records.map((r) => (
        <span key={`${r.type} ${r.value}`}>
          {r.type} {r.name} → {r.value} <CopyButton text={r.value} />
        </span>
      ))}
      {records.length === 0 && (
        <span className="font-sans text-mut">
          This server has no public IP in its config; point the name at it.
        </span>
      )}
      <span className="font-sans">
        {ok ? (
          <span className="text-ok">✓ resolves</span>
        ) : (
          <span className="text-mut">
            Resolves now to{" "}
            <span className="font-mono">
              {resolved.length ? resolved.join(", ") : "nothing"}
            </span>
            . Create the record at your DNS provider, without a proxy.
          </span>
        )}
      </span>
    </span>
  );
}

function wildcardState(w: Wildcard): State {
  switch (w.status) {
    case "active":
      return w.reason
        ? { tone: "warn", glyph: "▲", label: "renewal failing" }
        : { tone: "ok", glyph: "●", label: "wildcard" };
    case "issuing":
      return { tone: "prog", glyph: "◐", label: "issuing" };
    case "failed":
      return { tone: "fail", glyph: "✕", label: "failed" };
    default:
      return { tone: "mut", glyph: "○", label: "one per hostname" };
  }
}

function Wildcards({ wildcards }: { wildcards: Wildcard[] }) {
  const retry = useRetryWildcards();
  return (
    <Panel>
      <table>
        <thead>
          <tr>
            <th>Generated hostnames</th>
            <th className="max-sm:hidden">Servers</th>
            <th className="max-sm:hidden">Certificate</th>
            <th className="max-sm:hidden">Expires</th>
            <th className="max-sm:hidden">Renews</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {wildcards.map((w) => {
            const failing = w.status === "failed" || !!w.reason;
            return (
              <WildcardRow
                key={w.base_domain}
                wildcard={w}
                retry={
                  failing &&
                  w.status !== "unavailable" && (
                    <Act
                      small
                      cli="dock cloudflare retry"
                      disabled={retry.isPending}
                      onClick={() => retry.mutate()}
                    >
                      Retry
                    </Act>
                  )
                }
              />
            );
          })}
        </tbody>
      </table>
      <ErrorText error={retry.error} />
    </Panel>
  );
}

function WildcardRow({
  wildcard: w,
  retry,
}: {
  wildcard: Wildcard;
  retry: ReactNode;
}) {
  const renews = w.retry_at
    ? `retry ${clock(w.retry_at)}`
    : w.renew_at
      ? day(w.renew_at)
      : "·";
  return (
    <>
      <tr className={w.reason ? "[&>td]:border-0" : ""}>
        <td className="py-2 max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
          <span className="font-mono">*.{w.base_domain}</span>
          <span className="block text-2xs text-mut sm:hidden">
            <StateText state={wildcardState(w)} />{" "}
            {w.not_after && `expires ${day(w.not_after)} · `}
            {(w.servers ?? []).join(", ")}
          </span>
        </td>
        <td className="py-2 text-mut max-sm:hidden">
          {(w.servers ?? []).join(", ")}
        </td>
        <td className="py-2 max-sm:hidden">
          <StateText state={wildcardState(w)} />
        </td>
        <td className="py-2 text-mut max-sm:hidden">
          {w.not_after ? day(w.not_after) : "·"}
        </td>
        <td className="py-2 text-mut max-sm:hidden">{renews}</td>
        <td className="sm:w-full py-1.5 text-right">{retry}</td>
      </tr>
      {w.reason && (
        <tr>
          <td colSpan={6} className="pb-2 whitespace-normal text-mut">
            {w.reason}
          </td>
        </tr>
      )}
    </>
  );
}
