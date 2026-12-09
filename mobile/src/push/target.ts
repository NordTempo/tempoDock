/** Where a tapped push opens: an alert's screen, or the Inbox for a group. */
export type PushTarget =
  | {
      pathname: "/alert/[account]/[id]";
      params: { account: string; id: string };
    }
  | "/";

/**
 * The screen a push's data points at, for the signed-in account keys:
 * the alert it is about, the Inbox for a group of alerts, or nothing for
 * a push from an account this phone no longer has.
 */
export function pushTarget(
  data: unknown,
  accounts: readonly string[],
): PushTarget | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const { account, alert } = data as { account?: unknown; alert?: unknown };
  if (typeof account !== "string" || !accounts.includes(account)) {
    return undefined;
  }
  if (typeof alert !== "number" || !Number.isInteger(alert) || alert <= 0) {
    return "/";
  }
  return {
    pathname: "/alert/[account]/[id]",
    params: { account, id: String(alert) },
  };
}
