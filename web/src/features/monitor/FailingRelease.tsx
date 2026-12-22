import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useMemo, useState } from "react";
import {
  queries,
  useCanDeploy,
  useReleaseHistory,
  useService,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { clock, pct } from "../../ui/format";
import { Button } from "../../ui/kit";
import { AttentionRow as Row } from "../service/AttentionRow";
import { RollbackConfirm } from "../service/ReleasesTable";
import { failingSince, touched } from "./signals";
import { monitorViews } from "./views";

const around = 30 * 60_000;
const hour = 3_600_000;

/** The release this service's requests fail since, if there is one. */
export function useFailingRelease(ref: ServiceRef) {
  const { domains } = useService(ref);
  const releases = useReleaseHistory(ref);
  const { data: traffic, dataUpdatedAt: now } = useQuery({
    ...queries.serviceTraffic(ref, "24h"),
    enabled: domains.length > 0,
  });
  const found = useMemo(
    () => traffic && failingSince(traffic.points, releases, now),
    [traffic, releases, now],
  );
  const [from, to] = touched([found?.at ?? 0, now], hour);
  const { data: since } = useQuery({
    ...queries.trafficHours(
      ref,
      "24h",
      new Date(from).toISOString(),
      new Date(to).toISOString(),
    ),
    enabled: !!found,
  });
  if (!found) return;
  const paths = since?.paths ?? [];
  const failures = paths.reduce((n, p) => n + p.errors, 0);
  const worst = paths.find((p) => p.errors * 2 > failures);
  return { ...found, worst, now };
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
  const releases = useReleaseHistory(ref);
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
                range: now - at < 2.5 * hour ? "3h" : "24h",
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
