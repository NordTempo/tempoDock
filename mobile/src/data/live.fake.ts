import { QueryClient } from "@tanstack/react-query";
import type { AppStateStatus } from "react-native";

/**
 * A phone for live.unit.test.ts, which loads live.ts with this module in
 * place of React, React Native, Expo's fetch and the query client's hook.
 * `go` moves the app between states, `emit` sends an event down every open
 * stream, and `streams` counts the connections made so far.
 */
export class Phone {
  readonly client = new QueryClient({
    defaultOptions: { queries: { staleTime: 30_000, retry: false } },
  });
  /** One round trip in ms; a stream takes three to open. */
  rtt = 60;
  streams = 0;
  unmount: () => void = () => undefined;
  readonly #open = new Map<ReadableStreamDefaultController, string>();
  #listener: (state: AppStateStatus) => void = () => undefined;

  go(state: AppStateStatus) {
    AppState.currentState = state;
    this.#listener(state);
  }

  emit(event: string, server?: string) {
    const bytes = new TextEncoder().encode(`event: ${event}\ndata: {}\n\n`);
    for (const [stream, from] of this.#open)
      if (!server || from.startsWith(server)) stream.enqueue(bytes);
  }

  listen(listener: (state: AppStateStatus) => void) {
    this.#listener = listener;
    return { remove: () => this.listen(() => undefined) };
  }

  async connect(url: string, signal: AbortSignal) {
    this.streams++;
    await new Promise((done) => setTimeout(done, 3 * this.rtt));
    signal.throwIfAborted();
    const body = new ReadableStream({
      start: (stream) => {
        this.#open.set(stream, url);
        signal.addEventListener("abort", () => {
          this.#open.delete(stream);
          stream.error(signal.reason);
        });
      },
    });
    return new Response(body);
  }
}

let phone = new Phone();

/** Swaps in a new phone, in front and with nothing mounted. */
export function newPhone() {
  phone = new Phone();
  AppState.currentState = "active";
  return phone;
}

export const AppState = {
  currentState: "active" as AppStateStatus,
  addEventListener: (_: "change", listener: (state: AppStateStatus) => void) =>
    phone.listen(listener),
};

export const useQueryClient = () => phone.client;

export const useEffect = (effect: () => () => void) => {
  phone.unmount = effect();
};

export const fetch = (url: string, init: { signal: AbortSignal }) =>
  phone.connect(url, init.signal);
