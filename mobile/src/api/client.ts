import createClient, { type Client } from "openapi-fetch";
import type { Account } from "./accounts.ts";
import type { Problem, paths } from "./schema.ts";

/** A typed client for an account's server, sending its token and org. */
export type Api = Client<paths>;

const clients = new Map<string, { token: string; api: Api }>();

/** The typed API client for an account; one per account and token. */
export function api(account: Account): Api {
  const cached = clients.get(account.key);
  if (cached?.token === account.token) return cached.api;
  const client = createClient<paths>({
    baseUrl: account.server,
    headers: {
      Authorization: `Bearer ${account.token}`,
      "Dock-Org": account.org,
    },
  });
  clients.set(account.key, { token: account.token, api: client });
  return client;
}

/** A client for a server before sign-in: no token, or a token without an org yet. */
export const anonymous = (server: string, token?: string): Api =>
  createClient<paths>({
    baseUrl: server,
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  });

/** A failed call: the problem document's status, code and message. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

const isProblem = (body: unknown): body is Problem =>
  typeof body === "object" && body !== null && "detail" in body;

type Result<T> = { data?: T; error?: unknown; response: Response };

async function settle<T>(request: Promise<Result<T>>) {
  try {
    return await request;
  } catch (error) {
    if (error instanceof TypeError) {
      throw new ApiError(0, "unreachable", "Can't reach the server.");
    }
    throw error;
  }
}

function toError(response: Response, body: unknown) {
  if (isProblem(body)) return new ApiError(body.status, body.code, body.detail);
  return new ApiError(
    response.status,
    "",
    response.status >= 500
      ? `The server didn't answer properly (${response.status}).`
      : `The request failed (${response.status}).`,
  );
}

/** Resolves an openapi-fetch call to its body, or throws an ApiError. */
export async function body<T>(request: Promise<Result<T>>): Promise<T> {
  const { data, error, response } = await settle(request);
  if (!response.ok || data === undefined) throw toError(response, error);
  return data;
}

/** Like `body` for lists, which the API sends as null when empty. */
export const list = async <T>(request: Promise<Result<T[] | null>>) =>
  (await body(request)) ?? [];

/** Like `body` for calls without a response body (204). */
export async function done(request: Promise<Result<unknown>>) {
  const { error, response } = await settle(request);
  if (!response.ok) throw toError(response, error);
}
