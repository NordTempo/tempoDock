import { Link } from "@tanstack/react-router";
import { useEnvironment, useServers } from "../../data/queries";
import type { Environment, EnvRef, Server } from "../../data/types";
import { ago } from "../../ui/format";
import { StateText } from "../../ui/kit";
import { envServerState, serverState, versionBehind } from "../../ui/status";

/** "offline, last seen 5m ago": a server's status for titles. */
export function statusTitle(s: Server) {
  const seen =
    s.status === "offline" && s.last_seen_at
      ? `, last seen ${ago(s.last_seen_at)}`
      : "";
  return `${s.name} is ${serverState(s.status).label}${seen}`;
}

/**
 * The server an environment runs on, marked when deploys can't reach it:
 * "homelab ✕ offline" or "homelab ◐ updating", with a link to its page.
 * Only operators get server names; for everyone else it is "server ✕
 * offline", and nothing while the server is online and not updating.
 * The bare name says what it is in its title
 * ("Server homelab"), for places that don't say "server" beside it.
 */
export function EnvServer({ environment }: { environment: Environment }) {
  const { server: name, server_status: status } = environment;
  const flagged = status !== "online" || environment.server_updating;
  if (!name && !flagged) return null;
  const label = name ? (
    <Link
      to="/console/servers/$server"
      params={{ server: name }}
      className="font-mono text-inherit"
      title={`Server ${name}`}
    >
      {name}
    </Link>
  ) : (
    <span>server</span>
  );
  if (!flagged) return label;
  const state = envServerState(environment);
  return (
    <span title={`${name ? `Server ${name}` : "The server"} is ${state.label}`}>
      {label} <StateText state={state} />
    </span>
  );
}

/**
 * "Disabled: server homelab is offline." beside an action a deploy block
 * (`useDeployBlock`) turns off: red, but neutral while the server updates.
 */
export function DeployBlocked({
  env,
  reason,
}: {
  env: EnvRef;
  reason: string;
}) {
  const updating = useEnvironment(env).environment.server_updating;
  return (
    <span className={updating ? "text-mut" : "text-fail"}>
      Disabled: {reason}.{" "}
    </span>
  );
}

/** The control plane's dock version, which every server should match. */
export const useControlPlaneVersion = () =>
  useServers().find((s) => s.local)?.version ?? "";

/** "0.3.1", or "▲ 0.2.0 behind 0.3.1" in yellow. */
export function Version({ server }: { server: Server }) {
  const controlPlane = useControlPlaneVersion();
  if (!server.version) return <span className="text-faint">·</span>;
  if (!versionBehind(server.version, controlPlane)) {
    return <span className="font-mono text-mut">{server.version}</span>;
  }
  return (
    <span
      className="font-mono text-warn"
      title={`The control plane runs ${controlPlane}. Upgrade dock on ${server.name}.`}
    >
      ▲ {server.version}{" "}
      <span className="font-sans text-xs text-mut">behind {controlPlane}</span>
    </span>
  );
}

/** "direct" or "tunnel", with the tunnel's hostname. */
export function Ingress({ server }: { server: Server }) {
  if (server.status === "joining") return <span className="text-faint">·</span>;
  switch (server.ingress) {
    case "direct":
      return <span>its own address</span>;
    case "cloudflare_tunnel":
      return (
        <span>
          Cloudflare tunnel
          {server.tunnel_hostname && (
            <div className="font-mono text-xs text-mut">
              {server.tunnel_hostname}
            </div>
          )}
        </span>
      );
    default:
      return <span className="text-faint">·</span>;
  }
}
