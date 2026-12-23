import { useSuspenseQuery } from "@tanstack/react-query";
import { queries, useSession } from "../../data/queries";
import { Button, Page } from "../../ui/kit";
import { canCreateEnvironment } from "../create/access";
import { openCreate } from "../create/open";
import { Environments } from "./Environments";
import { Activity } from "./Live";
import { defaultEnvironment } from "./load";
import { ProjectHeader, type ProjectPage } from "./ProjectHeader";

/**
 * A live project's page: the shared header, then every environment with
 * its services, or the activity of one (the address's, else
 * defaultEnvironment). Settings and Compare are their own routes under
 * the same header.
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
  const overview = useSuspenseQuery(queries.overview(project)).data;
  const environment = named ?? defaultEnvironment(overview);
  const session = useSession();
  return (
    <>
      <ProjectHeader project={project} environment={environment} page={page} />
      <Page gap={page === "services" ? "gap-[14px]" : undefined}>
        {!environment ? (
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
          <Activity project={project} environment={environment} limit={50} />
        ) : (
          <Environments
            key={`${project}/${named ?? ""}`}
            project={project}
            named={named}
          />
        )}
      </Page>
    </>
  );
}
