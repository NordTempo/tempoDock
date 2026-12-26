import type { QueryClient } from "@tanstack/react-query";
import { api, currentOrg, list, noPrompt } from "../api/client";
import { keys, meAsks } from "./queries";

/**
 * Asks for the caller's organizations beside a full load's first /me,
 * outside the query cache; call it once that /me is on its way. Call `keep`
 * only once /me has returned a session: it waits for the answer and caches
 * it. With no usable answer (it failed, `left` aborted, or /me was asked
 * again or the organization changed meanwhile) nothing is cached, and the
 * page asks as usual.
 */
export function askOrgsEarly(queryClient: QueryClient, left: AbortSignal) {
  const org = currentOrg();
  const asks = meAsks();
  const cached = (key: readonly string[]) =>
    queryClient.getQueryData(key) !== undefined;
  if (!org || cached(keys.session) || cached(keys.orgs)) return undefined;
  const answer = list(
    api.GET("/api/v1/orgs", { signal: left, middleware: [noPrompt] }),
  ).catch(() => undefined);
  return async function keep() {
    const orgs = await answer;
    if (!orgs || left.aborted || meAsks() !== asks || currentOrg() !== org)
      return;
    if (!cached(keys.orgs)) queryClient.setQueryData(keys.orgs, orgs);
  };
}
