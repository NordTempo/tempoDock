import { useQuery, useQueryClient } from "@tanstack/react-query";
import * as SecureStore from "expo-secure-store";
import { Platform } from "react-native";

/**
 * A signed-in organization on a Dock server: where to call, who for, and
 * the token (kept in the keychain, never in the list itself). A platform
 * login (`platform` is its role) reads the server's own alerts and acts
 * in no organization: its org is "".
 */
export type Account = {
  /** server and org, unique per account and safe in a route. */
  key: string;
  server: string;
  org: string;
  user: string;
  operator: boolean;
  platform?: "operator" | "viewer";
  token: string;
};

type Stored = Omit<Account, "token">;

const listKey = "dock.accounts";
const tokenKey = (key: string) => `dock.token.${key.replace(/[^\w.-]/g, "_")}`;

// The web build is only for screenshots in a browser: no keychain there.
const store =
  Platform.OS === "web"
    ? {
        get: async (k: string) => globalThis.localStorage?.getItem(k) ?? null,
        set: async (k: string, v: string) =>
          globalThis.localStorage?.setItem(k, v),
        del: async (k: string) => globalThis.localStorage?.removeItem(k),
      }
    : {
        get: (k: string) => SecureStore.getItemAsync(k),
        set: (k: string, v: string) => SecureStore.setItemAsync(k, v),
        del: (k: string) => SecureStore.deleteItemAsync(k),
      };

/** The account key for a server's organization, "" for its platform login. */
export const accountKey = (server: string, org: string) =>
  `${new URL(server).host}~${org}`;

/** Every signed-in account and platform login, read from the keychain. */
export async function loadAccounts(): Promise<Account[]> {
  const raw = await store.get(listKey);
  const list: Stored[] = raw ? JSON.parse(raw) : [];
  const accounts = await Promise.all(
    list.map(async (a) => {
      const token = await store.get(tokenKey(a.key));
      return token ? { ...a, token } : null;
    }),
  );
  return accounts.filter((a) => a !== null);
}

async function save(accounts: Account[]) {
  const list: Stored[] = accounts.map(({ token: _, ...a }) => a);
  await store.set(listKey, JSON.stringify(list));
}

const queryKey = ["accounts"] as const;

const orgs = (list: Account[]) => list.filter((a) => !a.platform);
const platforms = (list: Account[]) => list.filter((a) => a.platform);

const useStored = <T>(select: (list: Account[]) => T) =>
  useQuery({
    queryKey,
    queryFn: loadAccounts,
    staleTime: Number.POSITIVE_INFINITY,
    select,
  });

/** Every signed-in organization, loaded once from the keychain. */
export const useAccounts = () => useStored(orgs).data;

/** Every platform login, at most one per server. */
export const usePlatformLogins = () => useStored(platforms).data;

/**
 * Whether the keychain could be read: `failed` with its error, and
 * `retry` to read it again.
 */
export function useKeychain() {
  const { error, refetch } = useStored(orgs);
  return { failed: error, retry: () => void refetch() };
}

let queue: Promise<unknown> = Promise.resolve();

/** Runs account changes one at a time, so none reads a list another is saving. */
const serial = <T>(change: () => Promise<T>): Promise<T> => {
  const next = queue.then(change);
  queue = next.catch(() => undefined);
  return next;
};

/**
 * Adds or replaces an account, and removes one, keeping the keychain in
 * step. Either drops what the account's queries cached, so a new sign-in
 * to the same org never sees the last one's data. `remove` resolves to
 * the server's platform login when it removed that server's last
 * organization, for the caller to sign out too.
 */
export function useAccountActions() {
  const client = useQueryClient();
  const change = async (key: string, next: (list: Account[]) => Account[]) => {
    const list = next(client.getQueryData<Account[]>(queryKey) ?? []);
    await save(list);
    await client.cancelQueries({ predicate: (q) => q.queryKey[1] === key });
    client.removeQueries({ predicate: (q) => q.queryKey[1] === key });
    client.setQueryData(queryKey, list);
  };
  return {
    add: (account: Account) =>
      serial(async () => {
        await store.set(tokenKey(account.key), account.token);
        await change(account.key, (list) => [
          ...list.filter((a) => a.key !== account.key),
          account,
        ]);
      }),
    remove: (key: string) =>
      serial(async () => {
        const list = client.getQueryData<Account[]>(queryKey) ?? [];
        const gone = list.find((a) => a.key === key);
        const rest = list.filter((a) => a.key !== key);
        await change(key, () => rest);
        await store.del(tokenKey(key));
        const here = (a: Account) => a.server === gone?.server;
        const last =
          !gone?.platform && !rest.some((a) => here(a) && !a.platform);
        return last ? rest.find((a) => here(a) && a.platform) : undefined;
      }),
  };
}

/** Every signed-in account, read from the keychain outside React, as background tasks do. */
export { load as loadAccounts };
