import { api, body } from "../../api/client";
import { useAction } from "../../data/mutations";
import { servicePath, useService, useWhyNot } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useMountEffect } from "../../ui/hooks";
import { TerminalSession } from "./TerminalSession";

/**
 * A terminal in the container of the service's active release (ADR 0111),
 * through a ticket that checks admin and the lock. With `connect` it
 * connects by itself, for a button that asked for it. Unmounting closes it
 * and calls `onClosed`, so the next one waits to be asked again.
 */
export function ShellPanel({
  serviceRef: ref,
  connect,
  onClosed,
}: {
  serviceRef: ServiceRef;
  connect: boolean;
  onClosed: () => void;
}) {
  const { service } = useService(ref);
  useMountEffect(() => onClosed);
  const denied = useWhyNot("admin", ref);
  const ticket = useAction(
    () =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/exec-tickets",
          { params: { path: servicePath(ref) } },
        ),
      ),
    () => [],
  );
  const p = servicePath(ref);
  const at = (s: string) => encodeURIComponent(s);
  return (
    <TerminalSession
      ticket={ticket}
      socket={`/api/v1/projects/${at(p.project)}/environments/${at(p.environment)}/services/${at(p.service)}/exec/ws`}
      protocol="dock-exec"
      cli={`dock exec -s ${ref.service} -e ${ref.environment}`}
      reason={
        service.active_release
          ? denied
          : "deploy first: a shell opens in the running container"
      }
      facts={(tk) => {
        const release = tk?.release ?? service.active_release;
        return (
          <>
            {tk && (
              <span>
                Container{" "}
                <span className="font-mono text-sec">{tk.container}</span>
              </span>
            )}
            {release !== undefined && (
              <span>
                release <span className="font-mono text-sec">r{release}</span>
              </span>
            )}
          </>
        );
      }}
      idle={
        <>
          A shell in the container that serves traffic now, so what you change
          there is live.
        </>
      }
      ends="Ends when you leave this page or the container restarts."
      height="h-[55vh]"
      connectNow={connect}
    />
  );
}
