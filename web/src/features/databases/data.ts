import { queryOptions, useSuspenseQuery } from "@tanstack/react-query";
import { api, body } from "../../api/client";

/** The organization's databases, for invalidating them. */
export const databasesKey = ["databases"] as const;

export const databasesQuery = queryOptions({
  queryKey: databasesKey,
  queryFn: async () => (await body(api.GET("/api/v1/org/databases"))) ?? [],
});

export const useDatabases = () => useSuspenseQuery(databasesQuery).data;
