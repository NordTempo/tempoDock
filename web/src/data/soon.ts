import type {
  Query,
  QueryClient,
  QueryFilters,
  QueryKey,
} from "@tanstack/react-query";

const SPACING = 1000;
const LONGEST = 10_000;

const open = new Map<string, { again: boolean }>();

/**
 * Runs `read` at once. Calls with the same `id` within a second of that,
 * or while it still runs (for 10 seconds at most), become one more run
 * after it, so the last call always has a run that started after it.
 */
export function soon(id: string, read: () => Promise<unknown>) {
  const waiting = open.get(id);
  if (waiting) {
    waiting.again = true;
    return;
  }
  const window = { again: false };
  open.set(id, window);
  let cap: ReturnType<typeof setTimeout> | undefined;
  const longest = new Promise((done) => {
    cap = setTimeout(done, LONGEST);
  });
  const spaced = new Promise((done) => setTimeout(done, SPACING));
  void Promise.allSettled([Promise.race([read(), longest]), spaced]).then(
    () => {
      clearTimeout(cap);
      open.delete(id);
      if (window.again) soon(id, read);
    },
  );
}

/** The reads an invalidation of these queries wouldn't start anew. */
const leftRunning = (queryClient: QueryClient, filters: QueryFilters) =>
  queryClient
    .getQueryCache()
    .findAll({ ...filters, fetchStatus: "fetching" })
    .filter((q) => q.state.data === undefined || !q.isActive());

/**
 * Invalidates the queries and waits for their reads. One an invalidation
 * leaves running, as it loads for the first time or no page shows it, may
 * answer from before the call, so it is invalidated again once it ends.
 */
export async function readAnew(
  queryClient: QueryClient,
  filters: { queryKey: QueryKey; predicate: (query: Query) => boolean },
) {
  const running = leftRunning(queryClient, filters);
  const ended = Promise.allSettled(running.map((q) => q.promise));
  await queryClient.invalidateQueries(filters);
  if (!running.length) return;
  await ended;
  await queryClient.invalidateQueries(
    {
      queryKey: filters.queryKey,
      predicate: (q) => running.includes(q) && filters.predicate(q),
    },
    { cancelRefetch: false },
  );
}

/**
 * Runs `run`, or once more after the run that `state` says is under way,
 * however many calls come meanwhile and also when that run fails. The
 * first call ends with the last run, and fails if that one did.
 */
export async function oneAtATime(
  state: { running: boolean; again: boolean },
  run: () => Promise<unknown>,
) {
  if (state.running) {
    state.again = true;
    return;
  }
  state.running = true;
  try {
    do {
      state.again = false;
      await run().catch((error) => {
        if (!state.again) throw error;
      });
    } while (state.again);
  } finally {
    state.running = false;
  }
}

let gaps = 0;

/**
 * Reads everything `predicate` takes again after events were missed. No
 * patch from before (patchLive) is applied to these reads: they may
 * answer with what a missed event said since. A read this leaves running
 * (see readAnew) is followed by another once it answered, which the
 * returned promise doesn't wait for.
 */
export function readAfterGap(
  queryClient: QueryClient,
  predicate: (query: Query) => boolean,
) {
  gaps++;
  for (const query of leftRunning(queryClient, { predicate }))
    query.promise?.then(
      () => queryClient.invalidateQueries({ predicate: (q) => q === query }),
      () => {},
    );
  return queryClient.invalidateQueries({ predicate });
}

/**
 * Applies an event's patch to the queries under `queryKey`: now, and
 * again after each read of them in flight, whose answer may be from
 * before the event. A query waiting to be read again still is after it.
 * The patch must come out the same when applied twice.
 */
export function patchLive(
  queryClient: QueryClient,
  queryKey: QueryKey,
  patch: () => void,
) {
  const queries = queryClient.getQueryCache().findAll({ queryKey });
  const gap = gaps;
  const apply = () => {
    if (gap !== gaps) return;
    const stale = queries.filter((q) => q.state.isInvalidated);
    patch();
    for (const query of stale) query.invalidate();
  };
  const replay = (query: Query, ended?: Promise<unknown>) => {
    const read = query.promise;
    if (!read || read === ended || query.state.fetchStatus !== "fetching")
      return;
    void read.then(apply, () => replay(query, read));
  };
  apply();
  for (const query of queries) replay(query);
}
