import { useState } from "react";
import { useDeployBlock, useWhyNot } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { Act, Confirm, ErrorText } from "../../ui/kit";
import { useRedeploy } from "./data";
import type { OldAddress } from "./domainChecks";

/**
 * Which old address a service still has and in which variables. `start`
 * is "still" after the service's name, and "Still" beside it.
 */
export function OldAddressWords({
  start,
  old,
}: {
  start: "still" | "Still";
  old: OldAddress;
}) {
  const whose = old.of === old.service ? "its" : `${old.of}'s`;
  const variables = old.variables.join(", ");
  return (
    <>
      {start} runs with {whose} old address
      <span className="text-mut">
        {" · "}
        {variables}
        {old.running && (
          <>
            {old.variables.length > 1 ? " have " : " has "}
            <span className="font-mono wrap-anywhere">{old.running}</span>
          </>
        )}
        {!old.address &&
          `, and ${old.of} has no domain left, so the next deploy fails`}
      </span>
    </>
  );
}

/**
 * Deploys the running image again, so the service gets its address and
 * variables as they are now. Asks first where it's down meanwhile.
 */
export function Redeploy({
  serviceRef: ref,
  stateful,
}: {
  serviceRef: ServiceRef;
  stateful: boolean;
}) {
  const denied = useWhyNot("deploy", ref);
  const blocked = useDeployBlock(ref);
  const redeploy = useRedeploy();
  const [asking, setAsking] = useState(false);
  const cli = `dock redeploy -s ${ref.service} -e ${ref.environment}`;
  const start = () =>
    redeploy.mutate(ref, { onSuccess: () => setAsking(false) });
  return (
    <>
      {!asking && <ErrorText error={redeploy.error} />}
      <Act
        small
        cli={cli}
        aria-label={`Redeploy ${ref.service}`}
        disabled={!!denied || !!blocked || redeploy.isPending}
        title={denied ?? blocked ?? "The same image, without a build"}
        onClick={stateful ? () => setAsking(true) : start}
      >
        Redeploy
      </Act>
      {asking && (
        <Confirm
          title={`Redeploy ${ref.service} in ${ref.environment}?`}
          action={`Redeploy ${ref.service}`}
          cli={cli}
          pending={redeploy.isPending}
          error={redeploy.error}
          onConfirm={start}
          onCancel={() => {
            redeploy.reset();
            setAsking(false);
          }}
        >
          The same image with its variables and domains as they are now.{" "}
          <b>{ref.service} is down for a few seconds</b>: only one copy can use
          its volume at a time.
        </Confirm>
      )}
    </>
  );
}
