import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, useLocation } from "@tanstack/react-router";
import { useState } from "react";
import { servicePath } from "../data/queries";
import { Composer } from "../features/jobs/Composer";
import { jobQueries } from "../features/jobs/data";
import { JobsPanel } from "../features/jobs/JobsPanel";
import { Runs } from "../features/jobs/Runs";
import { runQueries } from "../features/runs/data";
import { useLinkedTarget } from "../ui/hooks";
import { SectionHead } from "../ui/kit";

// A service's Jobs tab (ADR 0076): what runs in its image besides the
// service. One command box runs a command once (ADR 0048) or adds it as
// a scheduled job (ADR 0054), #run; then the jobs, and every run of both
// newest first. The header's "···" › Run a command opens #run and lands
// in the box.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/jobs",
)({
  loader: async ({ context: { queryClient }, params }) => {
    const ref = servicePath(params);
    const [jobs] = await Promise.all([
      queryClient.ensureQueryData(jobQueries.list(ref)),
      queryClient.ensureQueryData(runQueries.list(ref)),
    ]);
    await Promise.all(
      jobs.map((j) =>
        queryClient.ensureQueryData(jobQueries.runs(ref, j.name)),
      ),
    );
  },
  component: JobsTab,
});

function JobsTab() {
  const ref = servicePath(Route.useParams());
  const jobs = useSuspenseQuery(jobQueries.list(ref)).data;
  const [openRun, setOpenRun] = useState<number | null>(null);
  const hash = useLocation({ select: (l) => l.hash });
  useLinkedTarget(hash === "run" ? hash : undefined, () =>
    document
      .querySelector<HTMLElement>("#run input")
      ?.focus({ preventScroll: false }),
  );
  return (
    <>
      <section id="run" aria-label="Run a command">
        <Composer serviceRef={ref} onStarted={setOpenRun} />
      </section>
      {jobs.length > 0 && (
        <section aria-labelledby="jobs-head">
          <SectionHead id="jobs-head">Scheduled</SectionHead>
          <JobsPanel serviceRef={ref} jobs={jobs} onRan={setOpenRun} />
        </section>
      )}
      <section aria-labelledby="runs-head">
        <SectionHead id="runs-head">Runs</SectionHead>
        <Runs serviceRef={ref} jobs={jobs} open={openRun} onOpen={setOpenRun} />
      </section>
    </>
  );
}
