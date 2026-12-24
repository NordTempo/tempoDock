import { useState } from "react";
import { useUpdateServer } from "../../data/mutations";
import type { Server } from "../../data/types";
import { Check, Confirm, ErrorText } from "../../ui/kit";
import { Saved } from "../create/form";

/**
 * Whether operators may open a root shell on a server. Turning it on asks
 * first, naming its effect; turning it off doesn't.
 */
export function ShellSwitch({ server }: { server: Server }) {
  const update = useUpdateServer();
  const [asking, setAsking] = useState(false);
  const { name } = server;
  const apply = (shell: boolean) =>
    update.mutate(
      { name, patch: { shell } },
      { onSuccess: () => setAsking(false) },
    );
  return (
    <>
      <span className="inline-flex flex-wrap items-center gap-x-3">
        <Check
          label={
            <>
              Root shell from the console and{" "}
              <span className="font-mono">dock server shell</span>, for
              operators
            </>
          }
          checked={server.shell}
          disabled={update.isPending}
          onChange={(on) => {
            if (!on) {
              setAsking(false);
              return apply(false);
            }
            update.reset();
            setAsking(true);
          }}
        />
        <Saved ok={update.isSuccess} />
      </span>
      {asking ? (
        <Confirm
          action="Turn on"
          cli={`dock server update ${name} --shell`}
          pending={update.isPending}
          error={update.error}
          onConfirm={() => apply(true)}
          onCancel={() => {
            update.reset();
            setAsking(false);
          }}
        >
          <>
            Turn on the shell for{" "}
            <b className="font-mono font-medium">{name}</b>?{" "}
            <span className="text-mut">
              Operators can then open a root shell on {name} from the console
              and <span className="font-mono">dock server shell {name}</span>,
              and start, stop, remove and read the logs of containers Dock
              doesn't manage. Each session and action is in the audit log; what
              is typed isn't kept. Agents and org tokens can never open one.
            </span>
          </>
        </Confirm>
      ) : (
        <ErrorText error={update.error} />
      )}
    </>
  );
}
