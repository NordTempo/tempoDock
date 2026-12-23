import type { QueryClient } from "@tanstack/react-query";

let visit = 0;
const forgets = new Set<() => void>();

/**
 * Which visit to an organization this is: a number that is new after each
 * forgetOrg, and stays the same when an organization changes its slug. The
 * shell is keyed by it.
 */
export const orgVisit = () => visit;

/**
 * Registers how a module forgets the organization being left. For state
 * kept outside React and the query cache: an open dialog's target, a feed.
 */
export const onLeaveOrg = (forget: () => void) => {
  forgets.add(forget);
};

/**
 * Ends the visit: every module registered with onLeaveOrg forgets the
 * organization. Its queries stay; leaveOrg drops those too.
 */
export function forgetOrg() {
  visit++;
  for (const forget of forgets) forget();
}

/**
 * Drops everything held for the organization being left: its queries and
 * what modules registered with onLeaveOrg. Call it on every move to
 * another organization; the shell mounts afresh once the page changes.
 */
export function leaveOrg(queryClient: QueryClient) {
  queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== "orgs" });
  forgetOrg();
}
