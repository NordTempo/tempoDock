import { onLeaveOrg } from "./orgVisit";
import type { EnvRef } from "./types";

const typed = new Map<string, string>();
onLeaveOrg(() => typed.clear());

const id = (env: EnvRef, service: string | null | undefined, key: string) =>
  `${env.project}/${env.environment}/${service ?? ""}/${key}`;

/** Remembers what was staged; called once the stage mutation has saved. */
export function rememberTyped(
  env: EnvRef,
  service: string | null | undefined,
  set: Record<string, string> | undefined,
) {
  for (const [key, value] of Object.entries(set ?? {})) {
    typed.set(id(env, service, key), value);
  }
}

/** The value this session staged for a variable, if it did. */
export const typedValue = (
  env: EnvRef,
  service: string | null | undefined,
  key: string,
) => typed.get(id(env, service, key));
