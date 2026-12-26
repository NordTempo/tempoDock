import assert from "node:assert/strict";
import { QueryClient } from "@tanstack/react-query";
import type { AppStateStatus } from "react-native";

/**
 * A phone for live.unit.test.ts, which loads live.ts with this module in
 * place of React, React Native, Expo's fetch and the query client's hook.
 * `go` moves the app between states, `emit` sends an event down every open
 * stream and `end` closes them. `streams` counts the connections tried so
 * far, and `open` names the server of each one up or being made.
 */
export class Phone {
  readonly client = new QueryClient({
    defaultOptions: { queries: { staleTime: 30_000, retry: false } },
  });
  /** One round trip in ms; a stream takes three to open. */
  rtt = 60;
  streams = 0;
  online = true;
  /** What servers answer a new stream with. */
  status = 200;
  unmount: () => void = () => undefined;
  readonly #calls = new Map<AbortSignal, string>();
  readonly #up = new Map<ReadableStreamDefaultController, AbortSignal>();
  #listener: (state: AppStateStatus) => void = () => undefined;

  get open() {
    return [...this.#calls.values()];
  }

  go(state: AppStateStatus) {
    AppState.currentState = state;
    this.#listener(state);
  }

  emit(event: string, server?: string) {
    const bytes = new TextEncoder().encode(`event: ${event}\ndata: {}\n\n`);
    for (const [stream, signal] of this.#up)
      if (!server || this.#calls.get(signal) === server) stream.enqueue(bytes);
  }

  end() {
    for (const [stream, signal] of this.#up) {
      this.#calls.delete(signal);
      stream.close();
    }
    this.#up.clear();
  }

  listen(listener: (state: AppStateStatus) => void) {
    this.#listener = listener;
    return { remove: () => this.listen(() => undefined) };
  }

  async connect(url: string, signal: AbortSignal) {
    const server = new URL(url).origin;
    assert.ok(!this.open.includes(server), `a second stream to ${server}`);
    this.streams++;
    this.#calls.set(signal, server);
    const aborted = new Promise<never>((_, reject) =>
      signal.addEventListener("abort", () => {
        this.#calls.delete(signal);
        reject(signal.reason);
      }),
    );
    await Promise.race([
      aborted,
      new Promise((done) => setTimeout(done, 3 * this.rtt)),
    ]);
    if (!this.online || this.status !== 200) this.#calls.delete(signal);
    if (!this.online) throw new TypeError("offline");
    if (this.status !== 200) return new Response(null, { status: this.status });
    const body = new ReadableStream({
      start: (stream) => {
        this.#up.set(stream, signal);
        aborted.catch((reason) => {
          if (this.#up.delete(stream)) stream.error(reason);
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
