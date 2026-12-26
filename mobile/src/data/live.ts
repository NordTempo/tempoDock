import { type Query, useQueryClient } from "@tanstack/react-query";
import { fetch } from "expo/fetch";
import { useEffect } from "react";
import { AppState } from "react-native";
import type { Account } from "../api/accounts.ts";
import { sseParser } from "../api/sse.ts";

// Events that change nothing the app shows: per-minute numbers, logs
// and the lines of a deploy.
const quiet = new Set([
  "ready",
  "end",
  "usage",
  "traffic",
  "build_log",
  "release_event",
  "analytics",
]);

const gather = 1000;
const justLeft = 10_000;

/**
 * Follows each account's live event stream while the app is in front,
 * refetching that account's queries when something changes: at most once
 * a second, one refetch at a time, with one more after it for the events
 * it missed. Reconnects with backoff, and refetches a second after every
 * reconnect since events may have been missed. The first connect after a
 * return refetches at once, unless the account is being fetched already or
 * the app was left less than ten seconds ago, so quick switches don't each
 * refetch.
 */
export function useLive(accounts: readonly Account[]) {
  const client = useQueryClient();
  useEffect(() => {
    let stop: (() => void) | undefined;
    let left = 0;
    const start = () => {
      stop?.();
      const stops = accounts.map((account) => {
        const mine = { predicate: (q: Query) => q.queryKey[1] === account.key };
        const refetch = coalesce(() => client.invalidateQueries(mine));
        let first = true;
        const connected = () => {
          const now =
            first &&
            Date.now() - left >= justLeft &&
            client.isFetching(mine) === 0;
          first = false;
          refetch(now ? 0 : gather);
        };
        const abort = new AbortController();
        void follow(account, connected, refetch, abort.signal);
        return () => {
          refetch.cancel();
          abort.abort();
        };
      });
      stop = () => {
        for (const s of stops) s();
        stop = undefined;
      };
    };
    if (AppState.currentState === "active") start();
    const sub = AppState.addEventListener("change", (state) => {
      if (state === "active") start();
      else if (stop) {
        left = Date.now();
        stop();
      }
    });
    return () => {
      sub.remove();
      stop?.();
    };
  }, [accounts, client]);
}

async function follow(
  account: Account,
  connected: () => void,
  changed: () => void,
  signal: AbortSignal,
) {
  let tries = 0;
  while (!signal.aborted) {
    try {
      const response = await fetch(
        `${account.server}/api/v1/events?build_log=false`,
        {
          headers: {
            Accept: "text/event-stream",
            Authorization: `Bearer ${account.token}`,
            "Dock-Org": account.org,
          },
          signal,
        },
      );
      if (response.status === 401 || response.status === 403) return;
      if (!response.ok || !response.body)
        throw new Error(`events: ${response.status}`);
      connected();
      tries = 0;
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      const parse = sseParser();
      try {
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          for (const e of parse(decoder.decode(value, { stream: true }))) {
            if (!quiet.has(e.event)) changed();
          }
        }
      } finally {
        void reader.cancel().catch(() => undefined);
      }
    } catch {
      if (signal.aborted) return;
    }
    tries++;
    await wait(Math.min(30_000, 1000 * 2 ** tries), signal);
  }
}

function wait(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve) => {
    const done = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolve();
    };
    const timer = setTimeout(done, ms);
    signal.addEventListener("abort", done);
  });
}

function coalesce(run: () => Promise<unknown>) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let running = false;
  let again = false;
  let stopped = false;
  const call = (delay = gather) => {
    if (stopped || timer) return;
    if (running) {
      again = true;
      return;
    }
    timer = setTimeout(async () => {
      timer = undefined;
      running = true;
      await run().catch(() => undefined);
      running = false;
      if (again) {
        again = false;
        call();
      }
    }, delay);
  };
  call.cancel = () => {
    stopped = true;
    clearTimeout(timer);
  };
  return call;
}
