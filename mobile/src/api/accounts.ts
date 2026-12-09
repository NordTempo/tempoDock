import { useQuery, useQueryClient } from "@tanstack/react-query";
import * as SecureStore from "expo-secure-store";
import { Platform } from "react-native";

/**
 * A signed-in organization on a Dock server: where to call, who for, and
 * the token (kept in the keychain, never in the list itself).
 */
export type Account = {
  /** server and org, unique per account and safe in a route. */
  key: string;
  server: string;
  org: string;
  user: string;
  operator: boolean;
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

/** The account key for a server's organization. */
export const accountKey = (server: string, org: string) =>
  `${new URL(server).host}~${org}`;

async function load(): Promise<Account[]> {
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

/** Every signed-in account, loaded once from the keychain. */
export function useAccounts() {
  const { data } = useQuery({
    queryKey,
    queryFn: load,
    staleTime: Number.POSITIVE_INFINITY,
  });
  return data;
}

/** Adds or replaces an account, and removes one, keeping the keychain in step. */
export function useAccountActions() {
  const client = useQueryClient();
  const current = () => client.getQueryData<Account[]>(queryKey) ?? [];
  return {
    async add(account: Account) {
      await store.set(tokenKey(account.key), account.token);
      const next = [...current().filter((a) => a.key !== account.key), account];
      await save(next);
      client.setQueryData(queryKey, next);
    },
    async remove(key: string) {
      await store.del(tokenKey(key));
      const next = current().filter((a) => a.key !== key);
      await save(next);
      client.setQueryData(queryKey, next);
    },
  };
}
