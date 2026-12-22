import { useCanDeploy } from "../../data/queries";
import type { EnvironmentView } from "../../data/types";
import { Button } from "../../ui/kit";
import { openCreate } from "../create/open";
import {
  PreviewData,
  PreviewLine,
  PullRequestLink,
} from "../previews/PreviewParts";
import { ArchivedServices } from "./Archived";
import { SleepState } from "./EnvironmentSleep";
import { ServiceMap } from "./ServiceMap";

/**
 * The picked environment's services on the project page, as a map of what
 * uses what. A preview environment (ADR 0056) also shows its pull request
 * and data. The environment's actions are in the page header
 * (ProjectHeader).
 */
export function EnvironmentServices({ env }: { env: EnvironmentView }) {
  const { environment, services } = env;
  const ref = { project: environment.project, environment: environment.name };
  const canDeploy = useCanDeploy(ref);
  const pr = environment.preview;
  const newService = () => openCreate({ kind: "service", env: ref });
  return (
    <section aria-label={`${environment.name} services`}>
      {(pr || environment.sleep?.state === "asleep") && (
        <div className="mb-2.5 flex flex-wrap items-center gap-x-3 gap-y-1">
          {pr && <PullRequestLink pr={pr} />}
          <SleepState environment={environment} />
        </div>
      )}
      {pr && <PreviewLine env={ref} />}
      {pr && <PreviewData env={ref} canDeploy={canDeploy} />}
      {services.length === 0 ? (
        <p className="flex flex-wrap items-center gap-x-2.5 gap-y-2 border-y border-line py-3 text-mut">
          No services in {environment.name} yet.
          {canDeploy && (
            <Button small primary onClick={newService}>
              New service
            </Button>
          )}
          <span>
            {canDeploy ? "or deploy a directory with" : "Deploy one with"}{" "}
            <code className="font-mono text-fg">
              dock deploy -e {environment.name}
            </code>
          </span>
        </p>
      ) : (
        <ServiceMap env={env} />
      )}
      <ArchivedServices env={env} />
    </section>
  );
}
