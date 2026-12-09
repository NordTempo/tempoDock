/** A decision taken from a push's button: Approve or Deny on an access request. */
export type PushDecision = "approve" | "deny";

/**
 * Where a tapped push opens: an alert's screen, with the decision its
 * button asked for (the screen asks Face ID before it), or the Inbox for
 * a group.
 */
export type PushTarget =
  | {
      pathname: "/alert/[account]/[id]";
      params: { account: string; id: string; decide?: PushDecision };
    }
  | "/";

const decisions: readonly string[] = [
  "approve",
  "deny",
] satisfies PushDecision[];

const isDecision = (action: string): action is PushDecision =>
  decisions.includes(action);

/**
 * The screen a push's data points at, for the signed-in account keys and
 * the button tapped (the notification's own action identifier for a plain
 * tap): the alert it is about, the Inbox for a group of alerts, or
 * nothing for a push from an account this phone no longer has.
 */
export function pushTarget(
  data: unknown,
  accounts: readonly string[],
  action = "",
): PushTarget | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const { account, alert } = data as { account?: unknown; alert?: unknown };
  if (typeof account !== "string" || !accounts.includes(account)) {
    return undefined;
  }
  if (typeof alert !== "number" || !Number.isInteger(alert) || alert <= 0) {
    return "/";
  }
  const params = { account, id: String(alert) };
  return {
    pathname: "/alert/[account]/[id]",
    params: isDecision(action) ? { ...params, decide: action } : params,
  };
}
