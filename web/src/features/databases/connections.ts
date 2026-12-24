import { queryOptions, useQuery } from "@tanstack/react-query";
import { api, body } from "../../api/client";
import { useAction } from "../../data/action";
import { keys, useOrgAdmin } from "../../data/queries";
import type { EnvRef } from "../../data/types";
import type { CreateRequest } from "../create/open";
import { databasesKey, databasesQuery } from "./data";
import type {
  ConnectDatabase,
  CreateDatabase,
  DatabaseConnection,
} from "./list";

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
    ({ project, database, from }) =>
      from
        ? `Moved ${from} of ${project} into ${database}`
        : `Connected ${project} to ${database}`,
  );

/** The connection's place in the API. */
const place = (
  database: string,
  { project, environment, data }: DatabaseConnection,
) => ({
  params: { path: { database, project, environment }, query: { data } },
});

/** Removes a connection: its password stops working, its data stays. */
export const useDisconnectDatabase = (database: string) =>
  useAction(
    (c: DatabaseConnection) =>
      body(
        api.DELETE(
          "/api/v1/org/databases/{database}/connections/{project}/{environment}",
          place(database, c),
        ),
      ),
    touched,
    ({ project }, { note }) =>
      note
        ? [`Removed ${project}'s access: ${note}`, "info"]
        : `Removed ${project}'s access to ${database}`,
  );

/**
 * Moves a project's data to its own Postgres service `into`, in place of
 * what that holds, and removes the connection.
 */
export const useMoveOut = (database: string) =>
  useAction(
    ({ into, ...c }: DatabaseConnection & { into: string }) => {
      const { path, query } = place(database, c).params;
      return body(
        api.DELETE(
          "/api/v1/org/databases/{database}/connections/{project}/{environment}",
          { params: { path, query: { ...query, into } } },
        ),
      );
    },
    touched,
    ({ project, into }, { note }) =>
      note
        ? [`Moved ${project}'s data to ${into}: ${note}`, "info"]
        : `Moved ${project}'s data to ${into}`,
  );

/**
 * Gives a project a new password and deploys what uses it. The old one
 * ends once nothing runs with it.
 */
export const useNewDatabasePassword = (database: string) =>
  useAction(
    (c: DatabaseConnection) =>
      body(
        api.POST(
          "/api/v1/org/databases/{database}/connections/{project}/{environment}/password",
          place(database, c),
        ),
      ),
    touched,
    ({ project }, { made, left }) => {
      if (left && left.length > 0)
        return [
          `${left.join(", ")} in ${project} still has the old password: start or deploy it`,
          "info",
        ];
      return made
        ? `${project} has a new password for ${database}`
        : `${project} is still changing to its latest password for ${database}`;
    },
  );

/** Ends the password a project had before its latest new one. */
export const useEndDatabasePassword = (database: string) =>
  useAction(
    (c: DatabaseConnection) =>
      body(
        api.DELETE(
          "/api/v1/org/databases/{database}/connections/{project}/{environment}/password",
          place(database, c),
        ),
      ),
    touched,
    ({ project }) => `Ended ${project}'s old password for ${database}`,
  );

/** Deletes data of a shared database that no project is connected to. */
export const useDeleteSharedData = (database: string, environment: string) =>
  useAction(
    (data: string) =>
      body(
        api.DELETE("/api/v1/org/databases/{database}/data/{data}", {
          params: { path: { database, data }, query: { environment } },
        }),
      ),
    () => [databasesKey, ["audit"]],
    (data) => `Deleted ${data} from ${database}`,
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
