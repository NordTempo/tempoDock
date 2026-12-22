import { useSuspenseQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { queries, serviceRef, useSession } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Button, Page } from "../../ui/kit";
import { canCreateEnvironment } from "../create/access";
import { openCreate } from "../create/open";
import { DeployBanner } from "./DeployBanner";
import { EnvironmentServices } from "./EnvironmentServices";
import { Activity } from "./Live";
import { defaultEnvironment } from "./load";
import { Problems } from "./Problems";
import { ProjectHeader, type ProjectPage } from "./ProjectHeader";

/**
 * A live project's page, for one environment at a time (the address's,
 * else defaultEnvironment): the shared header, then deploys in flight,
 * what needs a look and the map of its services, or its activity.
 * Settings and Compare are their own routes under the same header.
 */
export function ProjectView({
  project,
  environment: named,
  page = "services",
}: {
  project: string;
  /** The environment in the address, if any. */
  environment?: string;
  page?: Extract<ProjectPage, "services" | "activity">;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const overview = useSuspenseQuery(queries.overview(project)).data;
  const environment = named ?? defaultEnvironment(overview);
  const env = overview.environments.find(
    (e) => e.environment.name === environment,
  );
  const session = useSession();
  const deploying = env?.services.filter((s) => s.deploying) ?? [];

  const watch = deploying[0];
  useShortcuts(
    watch
      ? [
          {
            key: "w",
            label: "watch deploy",
            run: () =>
              navigate({
                to: "/$org/$project/$environment/$service",
                params: { org, ...serviceRef(watch.service) },
              }),
          },
        ]
      : [],
  );

  return (
    <>
      <ProjectHeader project={project} environment={environment} page={page} />
      <Page>
        {!env ? (
          <p className="flex flex-wrap items-center gap-2.5 text-mut">
            No environments yet.
            {canCreateEnvironment(session, project) && (
              <Button
                small
                primary
                onClick={() => openCreate({ kind: "environment", project })}
              >
                New environment
              </Button>
            )}
          </p>
        ) : page === "activity" ? (
          <Activity
            project={project}
            environment={env.environment.name}
            limit={50}
          />
        ) : (
          <>
            {deploying.length > 0 && (
              <div className="flex flex-col gap-1.5">
                {deploying.map((s, i) => (
                  <DeployBanner
                    key={s.service.id}
                    service={s}
                    watchKey={i === 0}
                  />
                ))}
              </div>
            )}
            <Problems project={project} environment={env.environment.name} />
            <EnvironmentServices env={env} />
          </>
        )}
      </Page>
    </>
  );
}
