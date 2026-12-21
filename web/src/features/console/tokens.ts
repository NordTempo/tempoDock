import { queryOptions } from "@tanstack/react-query";
import { api, list } from "../../api/client";

export const platformTokensKey = ["console", "tokens"] as const;

/** The platform's tokens, for Console › Tokens and its route's loader. */
export const platformTokensQuery = () =>
  queryOptions({
    queryKey: platformTokensKey,
    queryFn: () => list(api.GET("/api/v1/console/tokens")),
  });
