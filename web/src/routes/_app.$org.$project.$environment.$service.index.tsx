import type { QueryClient } from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import {
  envPath,
  findService,
  queries,
  servicePath,
  useIsSharedDatabase,
  useRelease,
  useService,
} from "../data/queries";
import type { ProjectOverview, ServiceRef } from "../data/types";
import { RestoredFrom } from "../features/backups/Restored";
import { SharedProjects } from "../features/databases/SharedProjects";
import { OverviewSignals } from "../features/monitor/OverviewSignals";
import { monitorRange, plans, shownRange } from "../features/monitor/range";
import { failedNews } from "../features/overview/pipeline";
import { NeedsAttention } from "../features/service/Attention";
import { FailedDeploy } from "../features/service/FailedDeploy";
import { ReleaseHistory } from "../features/service/ReleaseHistory";
import { imageLabel } from "../features/service/releases";
import { ServiceAround } from "../features/service/ServiceAround";
import {
  ServiceFacts,
  StatusSentence,
} from "../features/service/ServiceHeader";
import { deploySteps, StepTable } from "../features/service/Steps";
import { useOrg } from "../shell/location";
import { useNow } from "../ui/clock";
import { elapsed } from "../ui/format";
import { Actor, actorKind, SectionHead } from "../ui/kit";
import { inFlight } from "../ui/status";

// A service at a glance (A2, ADR 0099): status, a failed deploy with its cause and
// fix, what else needs attention, its signals over the last hours, what
// it's connected to beside facts that each open their one home (uptime
// and visitors among them), the deploy in flight and the three newest
// releases (all of them on Releases). Connecting from your machine is in
// the header's "···" menu. The connections load first, so they don't push
// the rest down later; someone who can't read them gets the page without.
// The signals are asked for meanwhile, once it opens: not for a link the
// mouse only passes, as their history is large.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/",
)({
  loader: ({ context: { queryClient }, params, preload }) => {
    const ref = servicePath(params);
    if (!preload)
      void queryClient.ensureQueryData(queries.overview(ref.project)).then(
        (overview) => prefetchSignals(queryClient, ref, overview),
        () => {},
      );
    return queryClient.prefetchQuery(queries.serviceLinks(envPath(ref)));
  },
  component: ServiceOverview,
});

/** Asks for what OverviewSignals reads, by the same keys and with a query's
 * usual retries, which a prefetch goes without. */
function prefetchSignals(
  queryClient: QueryClient,
  ref: ServiceRef,
  overview: ProjectOverview,
) {
  const service = findService(overview, ref);
  if (!service?.active_release) return;
  const plan = plans[shownRange(monitorRange.get(), false)];
  void queryClient.prefetchQuery({
    ...queries.serviceStats(ref, plan.stats),
    retry: 3,
  });
  if (service.domains.length === 0) return;
  void queryClient.prefetchQuery({
    ...queries.serviceTraffic(ref, plan.traffic),
    retry: 3,
  });
  void queryClient.prefetchQuery({
    ...queries.serviceTraffic(ref, "24h"),
    retry: 3,
  });
}

function ServiceOverview() {
  const ref = servicePath(Route.useParams());
  const service = useService(ref);
  const current = service.deploying;
  const failed = failedNews(service);
  const sharedDatabase =
    useIsSharedDatabase(ref.project) && ref.service === ref.project;

  return (
    <div className="@container flex min-w-0 flex-col gap-7">
      {/* What serves, then what needs a look, said once (ADR 0076). */}
      <div className="flex flex-col gap-3">
        <StatusSentence view={service} />
        {failed && (
          <FailedDeploy serviceRef={ref} view={service} failed={failed} />
        )}
        <NeedsAttention serviceRef={ref} view={service} />
      </div>
      {sharedDatabase && (
        <SharedProjects
          database={ref.service}
          environment={ref.environment}
          engine={service.service.data_engine}
        />
      )}
      {service.active_release && <OverviewSignals serviceRef={ref} />}
      <div className="grid border-b border-soft @4xl:grid-cols-[minmax(0,1.15fr)_minmax(0,1fr)]">
        <ServiceAround serviceRef={ref} />
        <ServiceFacts serviceRef={ref} />
      </div>
      {service.service.template && <RestoredFrom serviceRef={ref} />}
      {current && (
        <DeployProgress
          key={current.number}
          serviceRef={ref}
          number={current.number}
        />
      )}
      <ReleaseHistory serviceRef={ref} deploying={!!current} short />
    </div>
  );
}

function DeployProgress({
  serviceRef: ref,
  number,
}: {
  serviceRef: ServiceRef;
  number: number;
}) {
  const org = useOrg();
  const { service } = useService(ref);
  const release = useRelease(ref, number);
  const now = useNow(inFlight(release.status));
  const steps = deploySteps(
    release,
    service.active_release ?? null,
    service.stateful,
    now,
  );
  return (
    <section aria-labelledby="progress">
      <SectionHead
        id="progress"
        aside={
          <>
            by{" "}
            <Actor
              name={release.created_by}
              kind={actorKind(release.created_by)}
            />{" "}
            · <span className="font-mono">{imageLabel(release)}</span> ·{" "}
            {elapsed(
              (release.finished_at ? Date.parse(release.finished_at) : now) -
                Date.parse(release.created_at),
            )}
          </>
        }
        right={
          <Link
            to="/$org/$project/$environment/$service/monitor"
            params={{ org, ...ref }}
            search={{ release: number, build: true }}
          >
            Build log
          </Link>
        }
      >
        r{release.number} progress
      </SectionHead>
      <StepTable steps={steps} />
    </section>
  );
}
