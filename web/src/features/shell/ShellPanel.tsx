import { Link } from "@tanstack/react-router";
import { api, body } from "../../api/client";
import { useAction } from "../../data/mutations";
import { servicePath, useService, useWhyNot } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { TerminalSession } from "./TerminalSession";

/**
 * The service's Shell tab (ADR 0111, mock A): a terminal in the container
 * of its active release, through a ticket that checks admin and the lock.
 * Leaving the tab closes it.
 */
export function ShellPanel({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const { service } = useService(ref);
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
          there is live. To run a command on the side, use{" "}
          <Link
            to="/$org/$project/$environment/$service/jobs"
            params={{ org, ...ref }}
          >
            Jobs
          </Link>
          .
        </>
      }
      ends="Ends when you leave this tab or the container restarts."
    />
  );
}
