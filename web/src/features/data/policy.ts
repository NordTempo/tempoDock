import type {
  DataEnvironmentKind,
  DataLevel,
  DataPolicyRule,
  DataSensitivity,
  DataSubject,
} from "./types";

// The data access policy's vocabulary (ADR 0016 section 4). Dock fetches
// and stores the policy in ./dockPolicy.ts.

/** A rule as set at a scope, without where it comes from. */
export type PolicyRule = Pick<
  DataPolicyRule,
  "subject" | "kind" | "level" | "sensitive"
>;

export const levels: DataLevel[] = [
  "none",
  "schema",
  "read",
  "propose",
  "write",
];
export const sensitivities: DataSensitivity[] = ["masked", "visible"];
export const subjects: DataSubject[] = ["role:read", "role:deploy", "tokens"];
export const kinds: DataEnvironmentKind[] = ["non_production", "production"];

/** What each level allows, in a few words. */
export const levelNotes: Record<DataLevel, string> = {
  none: "nothing",
  schema: "tables and columns, no rows",
  read: "browse rows, read-only SQL",
  propose: "also draft changes an admin approves",
  write: "also commit their own changes",
};

export const kindNames: Record<DataEnvironmentKind, string> = {
  non_production: "non-production",
  production: "production",
};
