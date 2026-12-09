import type { Query } from "@tanstack/react-query";
import type { PersistedClient } from "@tanstack/react-query-persist-client";
import type { Account } from "../api/accounts.ts";

const ref = "$account";

const isAccount = (v: unknown): v is Account =>
  typeof v === "object" && v !== null && "token" in v && "key" in v;

const isRef = (v: unknown): v is { [ref]: string } =>
  typeof v === "object" && v !== null && ref in v;

/**
 * Whether a query is kept on disk: an account's data, also after a failed
 * refresh, never the account list.
 */
export const persisted = (q: Pick<Query, "queryKey" | "state">) =>
  q.state.data !== undefined && q.queryKey[0] !== "accounts";

/**
 * The query cache as text for disk, every account in it reduced to its
 * key so no token is ever written.
 */
export const serialize = (client: PersistedClient) =>
  JSON.stringify(client, (key, v) =>
    key === "account" && isAccount(v) ? { [ref]: v.key } : v,
  );

/**
 * Reads the cache back with the accounts signed in now: their data comes
 * back linked to them, a signed-out account's is dropped.
 */
export function deserialize(
  text: string,
  accounts: readonly Account[],
): PersistedClient {
  const byKey = new Map(accounts.map((a) => [a.key, a]));
  const client: PersistedClient = JSON.parse(text, (_, v) =>
    isRef(v) ? (byKey.get(v[ref]) ?? null) : v,
  );
  client.clientState.queries = client.clientState.queries.filter((q) =>
    byKey.has(String(q.queryKey[1])),
  );
  client.clientState.mutations = [];
  return client;
}
