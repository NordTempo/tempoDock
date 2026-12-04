import {
  type DataTag,
  hashKey,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

/**
 * Follows a cached query after an action, outside any component: `settle`
 * sees its data now and after every change, until it returns true or the
 * query leaves the cache. For "say so once it finishes" (a restart's
 * release serving, a new domain's first DNS check), started from the
 * action's onSuccess instead of an effect watching state.
 */
export function watchQuery<T, E>(
  client: QueryClient,
  queryKey: DataTag<QueryKey, T, E>,
  settle: (data: T) => boolean,
) {
  const hash = hashKey(queryKey);
  const settled = () => {
    const data = client.getQueryData(queryKey);
    return data !== undefined && settle(data);
  };
  if (settled()) return;
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.query.queryHash !== hash) return;
    if (event.type === "removed") stop();
    else if (event.type === "updated" && event.action.type === "success") {
      if (settled()) stop();
    }
  });
}
