import { type ReactNode, useState } from "react";
import { useUpdateServer } from "../../data/mutations";
import type { Server } from "../../data/types";
import { ago, until } from "../../ui/format";
import { Act, ErrorText, StateText } from "../../ui/kit";
import { serverState } from "../../ui/status";
import { Version } from "./parts";

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt>{label}</dt>
      <dd className="min-w-0">{children}</dd>
    </>
  );
}

const none = (text: string) => <span className="text-mut">{text}</span>;

/**
 * How a server is connected to the control plane (status, versions,
 * ingress, key) and its base domain: the server page's Network row, opened.
 */
export function LinkSection({ server: s }: { server: Server }) {
  const ips = s.public_ips ?? [];
  return (
    <div className="flex flex-col gap-2">
      <dl className="props max-w-[960px] sm:grid-cols-[140px_minmax(0,1fr)]">
        <Fact label="Status">
          <StateText state={serverState(s.status)} />{" "}
          <span className="text-mut">{statusDetail(s)}</span>
        </Fact>
        {!s.local && (
          <Fact label="Last seen">
            {s.status === "online"
              ? "now"
              : s.last_seen_at
                ? ago(s.last_seen_at)
                : none("never")}
          </Fact>
        )}
        <Fact label="Versions">
          {s.docker_version && (
            <>
              <span className="text-mut">Docker</span>{" "}
              <span className="font-mono text-mut">{s.docker_version}</span>
              <span className="text-mut"> · </span>
            </>
          )}
          <span className="text-mut">dock</span> <Version server={s} />
        </Fact>
        <Fact label="Ingress">
          {s.status === "joining" ? (
            none("reported when it connects")
          ) : s.ingress === "cloudflare_tunnel" ? (
            <>
              Cloudflare tunnel
              {s.tunnel_hostname && (
                <>
                  <span className="text-mut">, custom domains CNAME to </span>
                  <span className="font-mono">{s.tunnel_hostname}</span>
                </>
              )}
            </>
          ) : (
            <>
              direct
              {ips.length > 0 && (
                <>
                  <span className="text-mut">, DNS points at </span>
                  <span className="font-mono">{ips.join(", ")}</span>
                </>
              )}
            </>
          )}
        </Fact>
        <Fact label="Key">
          {s.local ? (
            none("control plane, no link")
          ) : s.key_fingerprint ? (
            <span className="font-mono break-all">{s.key_fingerprint}</span>
          ) : s.status === "joining" ? (
            none("pinned when it joins")
          ) : (
            none("none, revoked")
          )}
        </Fact>
        <Fact label="Base domain">
          <BaseDomain key={s.base_domain} server={s} />
        </Fact>
      </dl>
    </div>
  );
}

const VIA = {
  tailscale: "Tailscale",
  lan: "LAN",
  internet: "the internet",
} as const satisfies Record<NonNullable<Server["link_via"]>, string>;

function statusDetail(s: Server) {
  switch (s.status) {
    case "online":
    case "incompatible":
      return [
        s.connected_at && `connected ${ago(s.connected_at)}`,
        s.link_via && `via ${VIA[s.link_via]}`,
      ]
        .filter(Boolean)
        .join(" ");
    case "offline":
      return [
        s.last_seen_at && `since ${ago(s.last_seen_at)}`,
        s.disconnect_reason,
      ]
        .filter(Boolean)
        .join(", ");
    case "joining":
      if (!s.join_expires_at) return "";
      return Date.parse(s.join_expires_at) > Date.now()
        ? `join token expires in ${until(s.join_expires_at)}`
        : "join token expired; remove it and add it again";
    case "revoked":
      return s.revoked_at && ago(s.revoked_at);
  }
}

function BaseDomain({ server }: { server: Server }) {
  const update = useUpdateServer();
  const saved = server.base_domain;
  const [value, setValue] = useState(saved);
  const domain = value.trim().toLowerCase();
  const changed = domain !== saved;
  return (
    <form
      aria-label="Base domain"
      className="flex flex-wrap items-center gap-x-3 gap-y-1.5"
      onSubmit={(e) => {
        e.preventDefault();
        if (changed) {
          update.mutate({
            name: server.name,
            patch: { base_domain: domain },
          });
        }
      }}
    >
      <input
        aria-label="Base domain"
        placeholder="up.example.dev"
        spellCheck={false}
        value={value}
        onChange={(e) => setValue(e.target.value)}
        className="field w-56 py-[3px] font-mono"
      />
      {changed && (
        <Act
          small
          primary
          type="submit"
          cli={`dock server update ${server.name} --base-domain ${domain || '""'}`}
          disabled={update.isPending}
        >
          Save
        </Act>
      )}
      <span className="text-mut">
        {domain ? (
          <>
            generated hostnames look like{" "}
            <span className="font-mono">web-shop-staging.{domain}</span>
          </>
        ) : (
          "none: services here get no generated hostnames"
        )}
      </span>
      <ErrorText error={update.error} />
    </form>
  );
}
