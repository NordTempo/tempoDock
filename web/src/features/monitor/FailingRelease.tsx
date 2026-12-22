import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useMemo, useState } from "react";
import {
  queries,
  useCanDeploy,
  useReleases,
  useService,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { clock, pct } from "../../ui/format";
import { Button } from "../../ui/kit";
import { AttentionRow as Row } from "../service/AttentionRow";
import { RollbackConfirm } from "../service/ReleasesTable";
import { failingSince } from "./signals";
import { monitorViews } from "./views";

const around = 30 * 60_000;

/** The release this service's requests fail since, if there is one. */
export function useFailingRelease(ref: ServiceRef) {
  const { domains } = useService(ref);
  const releases = useReleases(ref);
  const { data: traffic, dataUpdatedAt: now } = useQuery({
    ...queries.serviceTraffic(ref, "24h"),
    enabled: domains.length > 0,
  });
  return useMemo(() => {
    const found = traffic && failingSince(traffic.points, releases, now);
    if (!found) return;
    const failures = traffic.paths.reduce((n, p) => n + p.errors, 0);
    const worst = traffic.paths.find((p) => p.errors * 2 > failures);
    return { ...found, worst, now };
  }, [traffic, releases, now]);
}

/**
 * A row in Needs attention when requests started failing with a release:
 * how many, since which one and which path fails most, with the way to
 * look into it (Monitor, around that moment) and to roll back to the
 * release before.
 */
export function FailingRelease({
  serviceRef: ref,
  failing: { release, at, share, before, worst, now },
}: {
  serviceRef: ServiceRef;
  failing: NonNullable<ReturnType<typeof useFailingRelease>>;
}) {
  const org = useOrg();
  const { deploying } = useService(ref);
  const releases = useReleases(ref);
  const mayDeploy = useCanDeploy(ref);
  const [asking, setAsking] = useState(false);
  const back = before.release;
  return (
    <>
      <Row
        tone="fail"
        action={
          <>
            <Link
              to={monitorViews[0].to}
              params={{ org, ...ref }}
              search={{
                range: now - at < 2.5 * 3_600_000 ? "3h" : "24h",
                from: at - around / 2,
                to: Math.min(at + around, Math.ceil(now)),
              }}
              className="btn sm"
            >
              Look into it
            </Link>
            {mayDeploy && !deploying && back.status === "superseded" && (
              <Button small onClick={() => setAsking(true)}>
                Roll back to r{back.number}
              </Button>
            )}
          </>
        }
      >
        <span className="text-fail">{pct(share)} of requests fail</span> since r
        {release.number} went live {clock(new Date(at).toISOString())}
        {worst && (
          <span className="text-mut">
            {" "}
            · mostly{" "}
            <span className="font-mono">
              {worst.method} {worst.path}
            </span>
          </span>
        )}
      </Row>
      {asking && (
        <RollbackConfirm
          serviceRef={ref}
          target={back}
          serving={releases.find((r) => r.status === "active")}
          blocked={!!deploying}
          onDone={() => setAsking(false)}
        />
      )}
    </>
  );
}
