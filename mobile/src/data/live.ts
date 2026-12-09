import { useQueryClient } from "@tanstack/react-query";
import { fetch } from "expo/fetch";
import { useEffect } from "react";
import { AppState } from "react-native";
import type { Account } from "../api/accounts.ts";
import { sseParser } from "../api/sse.ts";

// Events that change nothing the app shows: per-minute numbers and logs.
const quiet = new Set([
  "ready",
  "end",
  "usage",
  "traffic",
  "build_log",
  "analytics",
]);

/**
 * Follows each account's live event stream while the app is in front,
 * refetching that account's queries (at most once a second) when
 * something changes. Reconnects with backoff, and refetches after every
 * reconnect since events may have been missed.
 */
export function useLive(accounts: readonly Account[]) {
  const client = useQueryClient();
  useEffect(() => {
    let stop: (() => void) | undefined;
    const start = () => {
      stop?.();
      const stops = accounts.map((account) => {
        const refetch = throttle(() =>
          client.invalidateQueries({
            predicate: (q) => q.queryKey[1] === account.key,
          }),
        );
        const abort = new AbortController();
        void follow(account, refetch, abort.signal);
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
      else stop?.();
    });
    return () => {
      sub.remove();
      stop?.();
    };
  }, [accounts, client]);
}

async function follow(
  account: Account,
  changed: () => void,
  signal: AbortSignal,
) {
  let tries = 0;
  while (!signal.aborted) {
    try {
      const response = await fetch(`${account.server}/api/v1/events`, {
        headers: {
          Accept: "text/event-stream",
          Authorization: `Bearer ${account.token}`,
          "Dock-Org": account.org,
        },
        signal,
      });
      if (response.status === 401 || response.status === 403) return;
      if (!response.ok || !response.body)
        throw new Error(`events: ${response.status}`);
      if (tries > 0) changed();
      tries = 0;
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      const parse = sseParser();
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        for (const e of parse(decoder.decode(value, { stream: true }))) {
          if (!quiet.has(e.event)) changed();
        }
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
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      resolve();
    });
  });
}

function throttle(run: () => void) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const call = () => {
    if (timer) return;
    timer = setTimeout(() => {
      timer = undefined;
      run();
    }, 1000);
  };
  call.cancel = () => clearTimeout(timer);
  return call;
}
