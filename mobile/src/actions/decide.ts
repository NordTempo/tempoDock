/** A decision a notification's Approve or Deny asks the alert screen to make. */
export type Decision = "approve" | "deny";

/** The `decide` route param as a Decision; anything else is none. */
export const decision = (param: unknown): Decision | undefined =>
  param === "approve" || param === "deny" ? param : undefined;
