import { type ReactNode, useState } from "react";
import { useUpdateServer } from "../../data/mutations";
import { useServers } from "../../data/queries";
import type { EnvironmentKind, Server, ServerPatch } from "../../data/types";
import { Check, Confirm } from "../../ui/kit";
import { kindLabel } from "../../ui/status";
import { Saved } from "../create/form";

type Ask = {
  patch: ServerPatch;
  action: string;
  cli: string;
  text: ReactNode;
  last?: boolean;
};

const acceptsField = {
  production: "accepts_production",
  non_production: "accepts_non_production",
} as const satisfies Record<EnvironmentKind, keyof Server>;

/**
 * An admin's switches for one server: which kinds it accepts, whether it
 * takes new placements and whether operators may open a root shell on it.
 * What it builds and scans is its builder's, on the Builders page (ADR
 * 0113, BuilderLine). Every change but turning the shell off asks first
 * (the `confirm` node, which the caller places), naming its effect, as a
 * danger when no other server does that work. A switch that would
 * leave production environments nowhere to run is disabled, with why.
 * Each switch says Saved beside it once its change went through. The
 * shell switch has its own `shellConfirm` and `shellError` nodes, for its
 * own section.
 */
export function useServerSwitches(server: Server) {
  const update = useUpdateServer();
  const servers = useServers();
  const [ask, setAsk] = useState<Ask | null>(null);
  const { name } = server;
  const apply = (patch: ServerPatch) =>
    update.mutate({ name, patch }, { onSuccess: () => setAsk(null) });
  const askFirst = (next: Ask) => {
    update.reset();
    setAsk(next);
  };
  const saved = (...fields: (keyof ServerPatch)[]) => (
    <Saved
      ok={
        update.isSuccess &&
        fields.some((f) => f in (update.variables?.patch ?? {}))
      }
    />
  );

  const kindSwitch = (kind: EnvironmentKind) => {
    const field = acceptsField[kind];
    const words = kindLabel[kind];
    const others = servers.filter(
      (s) => s.name !== name && s[field] && !s.disabled_for_placement,
    );
    const lastProduction =
      kind === "production" && server[field] && others.length === 0;
    return (
      <Check
        label={words}
        checked={server[field]}
        disabled={update.isPending || lastProduction}
        reason={lastProduction ? "The only production server." : undefined}
        onChange={(on) => {
          if (on)
            return askFirst({
              patch: { [field]: true },
              action: `Accept ${words}`,
              cli: `dock server update ${name} --${words}`,
              text: (
                <>
                  Place {words} environments on{" "}
                  <b className="font-mono font-medium">{name}</b>?{" "}
                  <span className="text-mut">
                    New ones can land here; environments elsewhere stay where
                    they are.
                  </span>
                </>
              ),
            });
          askFirst({
            patch: { [field]: false },
            action: `Stop ${words}`,
            cli: `dock server update ${name} --no-${words}`,
            last: others.length === 0,
            text: (
              <>
                Stop placing {words} environments on{" "}
                <b className="font-mono font-medium">{name}</b>?{" "}
                <span className="text-mut">
                  Environments already there stay.{" "}
                  {others.length
                    ? `New ones go to ${others.map((s) => s.name).join(", ")}.`
                    : ""}
                </span>
                {others.length === 0 && (
                  <span className="mt-2 block text-warn-text">
                    It is the only server that takes {words} environments: new
                    ones will have nowhere to run until another server takes
                    them.
                  </span>
                )}
              </>
            ),
          });
        }}
      />
    );
  };

  const lastPlacement =
    !server.disabled_for_placement &&
    !servers.some((s) => s.name !== name && !s.disabled_for_placement);

  const forShell = "shell" in (ask?.patch ?? update.variables?.patch ?? {});
  const confirm = ask && (
    <Confirm
      danger={ask.last}
      action={ask.action}
      cli={ask.cli}
      pending={update.isPending}
      error={update.error}
      onConfirm={() => apply(ask.patch)}
      onCancel={() => {
        update.reset();
        setAsk(null);
      }}
    >
      {ask.text}
    </Confirm>
  );

  return {
    accepts: (
      <span className="inline-flex flex-wrap items-center gap-x-3">
        {kindSwitch("production")}
        {kindSwitch("non_production")}
        {saved("accepts_production", "accepts_non_production")}
      </span>
    ),
    placement: (
      <span className="inline-flex flex-wrap items-center gap-x-3">
        <Check
          label="new placements"
          checked={!server.disabled_for_placement}
          disabled={update.isPending || lastPlacement}
          reason={lastPlacement ? "The only open server." : undefined}
          onChange={(on) => {
            if (on)
              return askFirst({
                patch: { disabled_for_placement: false },
                action: "Enable placement",
                cli: `dock server update ${name} --enable-placement`,
                text: (
                  <>
                    Place new projects on{" "}
                    <b className="font-mono font-medium">{name}</b> again?{" "}
                    <span className="text-mut">
                      New projects can land here.
                    </span>
                  </>
                ),
              });
            const last = lastPlacement;
            askFirst({
              patch: { disabled_for_placement: true },
              action: "Disable placement",
              cli: `dock server update ${name} --disable-placement`,
              last,
              text: (
                <>
                  Stop placing new projects on{" "}
                  <b className="font-mono font-medium">{name}</b>?{" "}
                  <span className="text-mut">
                    What is there stays, and its projects keep adding
                    environments here. Admins can still pin projects to it.
                  </span>
                  {last && (
                    <span className="mt-2 block text-warn-text">
                      It is the only server taking new projects: new ones will
                      have nowhere to go until another server takes them.
                    </span>
                  )}
                </>
              ),
            });
          }}
        />
        {saved("disabled_for_placement")}
      </span>
    ),
    shell: (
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
              setAsk(null);
              return apply({ shell: false });
            }
            askFirst({
              patch: { shell: true },
              action: "Turn on",
              cli: `dock server update ${name} --shell`,
              text: (
                <>
                  Turn on the shell for{" "}
                  <b className="font-mono font-medium">{name}</b>?{" "}
                  <span className="text-mut">
                    Operators can then open a root shell on {name} from the
                    console and{" "}
                    <span className="font-mono">dock server shell {name}</span>,
                    and start, stop, remove and read the logs of containers Dock
                    doesn't manage. Each session and action is in the audit log;
                    what is typed isn't kept. Agents and org tokens can never
                    open one.
                  </span>
                </>
              ),
            });
          }}
        />
        {saved("shell")}
      </span>
    ),
    confirm: !forShell && confirm,
    error: !forShell && !ask ? update.error : null,
    shellConfirm: forShell && confirm,
    shellError: forShell && !ask ? update.error : null,
  };
}
