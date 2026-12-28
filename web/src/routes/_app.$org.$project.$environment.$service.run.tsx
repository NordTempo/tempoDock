import { useSuspenseQuery } from "@tanstack/react-query";
import {
  createFileRoute,
  retainSearchParams,
  useLocation,
} from "@tanstack/react-router";
import { useRef, useState } from "react";
import { flushSync } from "react-dom";
import { servicePath, useWhyNot } from "../data/queries";
import type { ServiceRef } from "../data/types";
import { Composer } from "../features/jobs/Composer";
import { jobQueries } from "../features/jobs/data";
import { JobsPanel } from "../features/jobs/JobsPanel";
import { Runs } from "../features/jobs/Runs";
import { runQueries } from "../features/runs/data";
import { ShellPanel } from "../features/shell/ShellPanel";
import { useLinkedTarget } from "../ui/hooks";
import { Button, SectionHead } from "../ui/kit";

// A service's Run tab: what runs in it besides the service. A shell in its
// running container (ADR 0111) for admins, open while the address has
// ?shell=true, which links to this page keep; one command box that runs a
// command once (ADR 0048) or adds it as a scheduled job (ADR 0054), #run;
// then the jobs, and every run of both newest first. xterm.js loads with
// the shell.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/run",
)({
  validateSearch: (s: Record<string, unknown>): { shell?: boolean } =>
    s.shell === true || s.shell === 1 ? { shell: true } : {},
  search: { middlewares: [retainSearchParams(["shell"])] },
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
  component: RunTab,
});

function RunTab() {
  const params = Route.useParams();
  const ref = servicePath(params);
  return (
    <RunPage
      key={`${params.org}/${ref.project}/${ref.environment}/${ref.service}`}
      serviceRef={ref}
    />
  );
}

function RunPage({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const { shell } = Route.useSearch();
  const navigate = Route.useNavigate();
  const canShell = useWhyNot("admin", ref) === undefined;
  const [asked, setAsked] = useState(false);
  const closed = useRef(false);
  const showShell = (open: boolean) => {
    setAsked(open);
    closed.current = !open;
    navigate({ search: { shell: open || undefined }, resetScroll: false });
  };
  const jobs = useSuspenseQuery(jobQueries.list(ref)).data;
  const [openRun, setOpenRun] = useState<number | null>(null);
  const [again, setAgain] = useState({ command: "", n: 0 });
  const hash = useLocation({ select: (l) => l.hash });
  const focusBox = () =>
    document
      .querySelector<HTMLElement>("#run textarea")
      ?.focus({ preventScroll: false });
  useLinkedTarget(hash === "run" ? hash : undefined, focusBox);
  return (
    <>
      {shell && (
        <section aria-labelledby="shell-head">
          <SectionHead
            id="shell-head"
            right={
              <Button small onClick={() => showShell(false)}>
                Close
              </Button>
            }
          >
            Shell
          </SectionHead>
          <ShellPanel
            serviceRef={ref}
            connect={asked}
            onClosed={() => setAsked(false)}
          />
        </section>
      )}
      <section id="run" aria-labelledby="run-head">
        <SectionHead
          id="run-head"
          right={
            canShell &&
            !shell && (
              <Button
                small
                ref={(el) => {
                  if (closed.current) el?.focus();
                  closed.current = false;
                }}
                onClick={() => showShell(true)}
              >
                Open a shell <kbd>G X</kbd>
              </Button>
            )
          }
        >
          Run a command
        </SectionHead>
        <Composer
          key={again.n}
          serviceRef={ref}
          jobs={jobs.map((j) => j.name)}
          command={again.command}
          onStarted={setOpenRun}
        />
      </section>
      {jobs.length > 0 && (
        <section aria-labelledby="jobs-head">
          <SectionHead id="jobs-head">Scheduled</SectionHead>
          <JobsPanel serviceRef={ref} jobs={jobs} onRan={setOpenRun} />
        </section>
      )}
      <section aria-labelledby="runs-head">
        <SectionHead id="runs-head">Runs</SectionHead>
        <Runs
          serviceRef={ref}
          jobs={jobs}
          open={openRun}
          onOpen={setOpenRun}
          onAgain={(command) => {
            flushSync(() => setAgain((a) => ({ command, n: a.n + 1 })));
            focusBox();
          }}
        />
      </section>
    </>
  );
}
