import { useNavigate } from "@tanstack/react-router";
import {
  useRemoveServer,
  useRevokeServer,
  useRotateServerKey,
} from "../../data/mutations";
import { useServers } from "../../data/queries";
import type { Server } from "../../data/types";
import { plural } from "../../ui/format";
import { Confirm } from "../../ui/kit";
import { NoServerLeft } from "./RunsHere";
import { onlyHere } from "./runs";

/** What the server page's `···` asks before doing. */
export type ServerAsk = "rotate" | "revoke" | "remove";

/**
 * The dialog behind the server page's `···`: a new link key, revoking the
 * key, or removing the server (which offers a drain while environments
 * are still on it). Not for the control plane's own server.
 */
export function ServerActions({
  server: s,
  ask,
  onDrain,
  onClose,
}: {
  server: Server;
  ask: ServerAsk;
  onDrain: () => void;
  onClose: () => void;
}) {
  const rotate = useRotateServerKey();
  const revoke = useRevokeServer();
  const remove = useRemoveServer();
  const servers = useServers();
  const navigate = useNavigate();
  const envs = s.environments ? plural(s.environments, "environment") : "";
  const joining = s.status === "joining";
  const cancel = (reset: () => void) => () => {
    reset();
    onClose();
  };
  const name = <b className="font-mono font-medium">{s.name}</b>;

  switch (ask) {
    case "rotate":
      return (
        <Confirm
          action="Rotate key"
          cli={`dock server rotate-key ${s.name}`}
          pending={rotate.isPending}
          error={rotate.error}
          onConfirm={() =>
            rotate.mutate(s.name, { onSuccess: () => onClose() })
          }
          onCancel={cancel(rotate.reset)}
        >
          Give {name} a new link key?{" "}
          <span className="text-mut">
            It makes the key itself and reconnects with it within seconds; the
            old key stops working. Apps keep running.
          </span>
        </Confirm>
      );
    case "revoke":
      return (
        <Confirm
          danger
          action={`Revoke ${s.name}`}
          cli={`dock server revoke ${s.name}`}
          pending={revoke.isPending}
          error={revoke.error}
          onConfirm={() =>
            revoke.mutate(s.name, { onSuccess: () => onClose() })
          }
          onCancel={cancel(revoke.reset)}
        >
          Revoke {name}'s key?{" "}
          <span className="text-mut">
            It disconnects now and can't connect again until it is added again
            under this name.{" "}
            {envs
              ? `Apps in its ${envs} keep running there, but deploys, logs and domain changes stop.`
              : "Nothing is placed here."}
          </span>
        </Confirm>
      );
    case "remove":
      if (envs)
        return (
          <Confirm
            action="Plan a drain"
            title={`${s.name} isn't empty`}
            onConfirm={() => {
              onClose();
              onDrain();
            }}
            onCancel={onClose}
          >
            {envs} {s.environments === 1 ? "is" : "are"} still on {name}. Move{" "}
            {s.environments === 1 ? "it" : "them"} off first; a drain does it
            without downtime. Then remove the server.
          </Confirm>
        );
      return (
        <Confirm
          danger
          action={joining ? `Cancel ${s.name}` : `Remove ${s.name}`}
          cli={`dock server remove ${s.name}`}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() =>
            remove.mutate(s.name, {
              onSuccess: () => navigate({ to: "/console/servers" }),
            })
          }
          onCancel={cancel(remove.reset)}
        >
          {joining ? (
            <>
              Cancel joining {name}?{" "}
              <span className="text-mut">Its join token stops working.</span>
            </>
          ) : (
            <>
              Remove {name}?{" "}
              <span className="text-mut">
                Its key and statistics are deleted. To use the machine again,
                add it as a new server.
              </span>
              <NoServerLeft lines={onlyHere(s, servers)} />
            </>
          )}
        </Confirm>
      );
  }
}
