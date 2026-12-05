import { useReleases } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { RollbackConfirm } from "../service/ReleasesTable";

/**
 * The service's rollback confirm, from a release verdict: loaded when
 * Roll back is pressed, with the service's releases it needs.
 */
export default function RollBack({
  serviceRef,
  to,
  onDone,
}: {
  serviceRef: ServiceRef;
  to: number;
  onDone: () => void;
}) {
  const releases = useReleases(serviceRef);
  const target = releases.find((r) => r.number === to);
  // Past the releases loaded (failed deploys count too): the Releases
  // tab has them all.
  if (!target)
    return (
      <p className="mt-2 text-mut">
        r{to} isn't among the service's latest releases; roll back from its
        Releases tab.{" "}
        <button type="button" className="btn sm" onClick={onDone}>
          Close
        </button>
      </p>
    );
  return (
    <RollbackConfirm
      serviceRef={serviceRef}
      target={target}
      serving={releases.find((r) => r.status === "active")}
      onDone={onDone}
    />
  );
}
