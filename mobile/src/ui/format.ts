/** How long ago an ISO time was, in the Inbox's short form: now, 5m, 3h, 2d. */
export function ago(iso: string, now = Date.now()) {
  const minutes = Math.max(0, Math.floor((now - Date.parse(iso)) / 60_000));
  if (minutes < 1) return "now";
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h`;
  return `${Math.floor(hours / 24)}d`;
}

/** ago as a phrase: "just now", "5m ago". */
export function since(iso: string, now = Date.now()) {
  const short = ago(iso, now);
  return short === "now" ? "just now" : `${short} ago`;
}

/** Whether an ISO time falls on the same local day as now. */
export function today(iso: string, now = new Date()) {
  return new Date(iso).toDateString() === now.toDateString();
}

/** "1 deploy", "3 deploys". */
export const plural = (n: number, noun: string) =>
  `${n} ${noun}${n === 1 ? "" : "s"}`;
