import type { QueryClient } from "@tanstack/react-query";
import { api, currentOrg, list, noPrompt, orgMoves } from "../api/client";
import { keys } from "./queries";

/**
 * Asks for the caller's organizations beside a full load's first /me,
 * outside the query cache. Call `keep` only once /me has returned a
 * session: it caches the answer, waiting 2 s more for it at most. With no
 * usable answer (it failed or is late, `left` aborted, or the organization
 * changed meanwhile) nothing is cached, and the page asks as usual.
 */
export function askOrgsEarly(queryClient: QueryClient, left: AbortSignal) {
  const moves = orgMoves();
  const cached = (key: readonly string[]) =>
    queryClient.getQueryData(key) !== undefined;
  if (!currentOrg() || cached(keys.session) || cached(keys.orgs))
    return undefined;
  const request = new AbortController();
  const stop = () => request.abort();
  left.addEventListener("abort", stop);
  const answer = list(
    api.GET("/api/v1/orgs", { signal: request.signal, middleware: [noPrompt] }),
  ).catch(() => undefined);
  return async function keep() {
    AbortSignal.timeout(2_000).addEventListener("abort", stop);
    const orgs = await answer;
    if (!orgs || request.signal.aborted || orgMoves() !== moves) return;
    if (!cached(keys.orgs)) queryClient.setQueryData(keys.orgs, orgs);
  };
}
