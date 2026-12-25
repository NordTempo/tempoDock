import {
  hashKey,
  partialMatchKey,
  type QueryClient,
  type QueryKey,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { type NoticeAction, type NoticeTone, notify } from "../ui/notice";
import { readAnew, soon } from "./soon";

const awaiting = new Set<readonly QueryKey[]>();

/** True while a call in flight will refetch the query once it ends. */
export function refetchedOnSettle(queryKey: QueryKey) {
  for (const touched of awaiting)
    if (touched.some((t) => partialMatchKey(queryKey, t))) return true;
  return false;
}

/**
 * Refetches the subtree for a live event: at once, then at most once a
 * second while events keep coming, the last time after the last event.
 * What a call in flight refetches anyway is left to it.
 */
export function refetchSoon(queryClient: QueryClient, queryKey: QueryKey) {
  if (refetchedOnSettle(queryKey)) return;
  soon(hashKey(queryKey), () =>
    readAnew(queryClient, {
      queryKey,
      predicate: (q) => !refetchedOnSettle(q.queryKey),
    }),
  );
}

/**
 * Runs a call, then refetches the subtrees it touched, leaving them to it
 * while it runs (refetchedOnSettle). useAction's calls go through it; use
 * it directly for one that isn't a mutation, like a streamed query run.
 */
export async function settling<T>(
  queryClient: QueryClient,
  touched: QueryKey[],
  call: () => Promise<T>,
): Promise<T> {
  awaiting.add(touched);
  try {
    return await call();
  } finally {
    awaiting.delete(touched);
    await Promise.all(
      touched.map((queryKey) => queryClient.invalidateQueries({ queryKey })),
    );
  }
}

/**
 * A mutation that refetches what it touches before it resolves: `touches`
 * returns the subtrees (`() => []` for a call that changes nothing
 * cached, like a sign-in step). A call that puts its answer in the cache
 * does so in mutationFn. `said` is the notice once it is done, with an
 * action such as Undo. Side effects for one caller go in mutate's own
 * onSuccess, which runs after the refetch, and not if that took the
 * caller off the page.
 */
export function useAction<Vars, Data>(
  mutationFn: (vars: Vars) => Promise<Data>,
  touches: (vars: Vars) => QueryKey[],
  said?: (
    vars: Vars,
    data: Data,
  ) => string | [string, NoticeTone, NoticeAction?],
) {
  const queryClient = useQueryClient();
  return useMutation<Data, Error, Vars>({
    mutationFn: (vars) =>
      settling(queryClient, touches(vars), () => mutationFn(vars)),
    onSuccess:
      said &&
      ((data, vars) => {
        const s = said(vars, data);
        if (typeof s === "string") notify(s);
        else notify(...s);
      }),
  });
}
