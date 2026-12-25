import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { envPath, keys, queries, servicePath } from "../../data/queries";
import type { EnvRef, Project } from "../../data/types";

type Schemas = components["schemas"];
export type NewService = Schemas["CreateServiceRequest"];
export type GitConnect = Schemas["GitConnectRequest"];
export type GitConnected = Schemas["GitConnectResult"];

/** Creates an organization with the caller as its admin. */
export function useCreateOrg() {
  return useAction(
    (req: Schemas["CreateOrgRequest"]) =>
      body(api.POST("/api/v1/orgs", { body: req })),
    () => [keys.orgs],
  );
}

/**
 * Puts a project just created in the project list, once its overview is
 * loaded, so the sidebar tree and the page it navigates to don't wait on
 * it. For a mutationFn, with newProjectTouches as what it touches: they
 * list the project if its overview can't be loaded now.
 */
export async function listNewProject(queryClient: QueryClient, name: string) {
  const overview = queries.overview(name);
  await queryClient.prefetchQuery(overview);
  const project = queryClient.getQueryData(overview.queryKey)?.project;
  if (!project) return;
  queryClient.setQueryData<Project[]>(
    keys.projects,
    (old) => old && [...old.filter((p) => p.id !== project.id), project],
  );
}

/** What creating a project changes. */
export const newProjectTouches = [
  keys.projects,
  keys.servers,
  ["org", "environments"],
  ["audit"],
];

/** Creates a project with some of the organization's environments. */
export function useCreateProject() {
  const queryClient = useQueryClient();
  return useAction(
    async (req: Schemas["CreateProjectRequest"]) => {
      const project = await body(api.POST("/api/v1/projects", { body: req }));
      await listNewProject(queryClient, project.name);
      return project;
    },
    () => newProjectTouches,
  );
}

/** Creates an empty environment; the server places it. */
export const useCreateEnvironment = () =>
  useAction(
    ({
      project,
      name,
      server,
    }: {
      project: string;
      name: string;
      /** A platform operator's choice; omitted for automatic placement. */
      server?: string;
    }) =>
      body(
        api.POST("/api/v1/projects/{project}/environments", {
          params: { path: { project } },
          body: { name, server },
        }),
      ),
    ({ project }) => [
      keys.project(project),
      keys.servers,
      ["org", "environments"],
      ["audit"],
    ],
  );

/**
 * Creates a service, or a database from a template (which deploys right
 * away). Resolves with the new service.
 */
export const useCreateService = () =>
  useAction(
    ({ env, ...req }: { env: EnvRef } & NewService) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services",
          { params: { path: envPath(env) }, body: req },
        ),
      ),
    ({ env }) => [keys.overview(env.project), keys.env(env), ["audit"]],
  );

/** Connects a service to a GitHub repository (ADR 0018). */
export const useConnectGit = () =>
  useAction(
    ({ env, service, ...req }: { env: EnvRef; service: string } & GitConnect) =>
      body(
        api.PUT(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/git",
          { params: { path: servicePath({ ...env, service }) }, body: req },
        ),
      ),
    ({ env, service }) => [keys.git({ ...env, service }), ["audit"]],
  );
