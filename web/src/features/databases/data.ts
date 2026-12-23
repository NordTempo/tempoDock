import {
  queryOptions,
  useQuery,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { api, body } from "../../api/client";
import { useAction } from "../../data/action";
import { keys, useOrgAdmin } from "../../data/queries";
import type { EnvRef } from "../../data/types";
import type { CreateRequest } from "../create/open";
import type {
  ConnectDatabase,
  CreateDatabase,
  DatabaseConnection,
} from "./list";

/** The organization's databases, for invalidating them. */
export const databasesKey = ["databases"] as const;

export const databasesQuery = queryOptions({
  queryKey: databasesKey,
  queryFn: async () => (await body(api.GET("/api/v1/org/databases"))) ?? [],
});

export const useDatabases = () => useSuspenseQuery(databasesQuery).data;

/** Who is connected to a shared database in one of its environments. */
export const sharedDatabaseQuery = (database: string, environment: string) =>
  queryOptions({
    queryKey: [...databasesKey, database, environment],
    queryFn: async () => {
      const d = await body(
        api.GET("/api/v1/org/databases/{database}", {
          params: { path: { database }, query: { environment } },
        }),
      );
      return {
        ...d,
        connections: d.connections ?? [],
        unused: d.unused ?? [],
      };
    },
  });

/** Makes a shared database, or adds one for another environment to it. */
export const useCreateDatabase = () =>
  useAction(
    (req: CreateDatabase) =>
      body(api.POST("/api/v1/org/databases", { body: req })),
    ({ name }) => [databasesKey, keys.project(name), ["audit"]],
  );

const touched = ({ project, environment }: EnvRef) => [
  databasesKey,
  keys.project(project),
  keys.env({ project, environment }),
  ["audit"],
];

/** Connects a project to a shared database, which deploys its service. */
export const useConnectDatabase = () =>
  useAction(
    ({ database, ...req }: { database: string } & ConnectDatabase & EnvRef) =>
      body(
        api.POST("/api/v1/org/databases/{database}/connections", {
          params: { path: { database } },
          body: req,
        }),
      ),
    touched,
    ({ project, database }) => `Connected ${project} to ${database}`,
  );

/** Removes a connection: its password stops working, its data stays. */
export const useDisconnectDatabase = (database: string) =>
  useAction(
    ({ project, environment, data }: DatabaseConnection) =>
      body(
        api.DELETE(
          "/api/v1/org/databases/{database}/connections/{project}/{environment}",
          {
            params: {
              path: { database, project, environment },
              query: { data },
            },
          },
        ),
      ),
    touched,
    ({ project }, { note }) =>
      note
        ? [`Removed ${project}'s access: ${note}`, "info"]
        : `Removed ${project}'s access to ${database}`,
  );

/**
 * What New, Database opens in an environment: whoever may connect it to a
 * shared database picks one or its own; others get the templates.
 */
export function useNewDatabase() {
  const admin = useOrgAdmin();
  const { data } = useQuery(databasesQuery);
  return (env: EnvRef): CreateRequest =>
    admin && data?.some((d) => d.shared)
      ? { kind: "connect", to: env }
      : { kind: "service", env, source: "template", template: "postgres" };
}
