import type { Account } from "../api/accounts.ts";

/** A decision taken from a push's button: Approve or Deny on an access request. */
export type PushDecision = "approve" | "deny";

/**
 * Where a tapped push opens: an alert's screen, with the decision its
 * button asked for (the screen asks Face ID before it), the Inbox for a
 * group, or for an error alert its issue's page on the server (web).
 */
export type PushTarget =
  | {
      pathname: "/alert/[account]/[id]";
      params: { account: string; id: string; decide?: PushDecision };
    }
  | "/"
  | { web: string };

const decisions: readonly string[] = [
  "approve",
  "deny",
] satisfies PushDecision[];

const isDecision = (action: string): action is PushDecision =>
  decisions.includes(action);

const isID = (n: unknown): n is number =>
  typeof n === "number" && Number.isInteger(n) && n > 0;

/**
 * The screen a push's data points at, for the signed-in accounts and the
 * button tapped (the notification's own action identifier for a plain
 * tap): the issue page of an error alert, the alert it is about, the
 * Inbox for a group of alerts, or nothing for a push from an account
 * this phone no longer has.
 */
export function pushTarget(
  data: unknown,
  accounts: readonly Pick<Account, "key" | "server" | "org">[],
  action = "",
): PushTarget | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const { account, alert, error } = data as {
    account?: unknown;
    alert?: unknown;
    error?: unknown;
  };
  const signedIn = accounts.find((a) => a.key === account);
  if (typeof account !== "string" || !signedIn) return undefined;
  if (isID(error)) {
    const page = `/${encodeURIComponent(signedIn.org)}/errors/${error}`;
    return { web: new URL(page, signedIn.server).href };
  }
  if (!isID(alert)) return "/";
  const params = { account, id: String(alert) };
  return {
    pathname: "/alert/[account]/[id]",
    params: isDecision(action) ? { ...params, decide: action } : params,
  };
}
