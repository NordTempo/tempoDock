import type { EnvironmentView } from "../../data/types";

const small = 3;

/** Whether a project has so few services that its page shows more of each. */
export const isSmall = (environments: readonly EnvironmentView[]) =>
  new Set(environments.flatMap((e) => e.services.map((s) => s.service.name)))
    .size <= small;

/**
 * The environments a project's page opens at first, by name: production
 * (without one, the first), in a small project every one that isn't a
 * pull request's, and `named`, the one in the address.
 */
export function startOpen(
  environments: readonly EnvironmentView[],
  named?: string,
): ReadonlySet<string> {
  const lasting = environments.filter((e) => !e.environment.preview);
  const production = lasting.filter((e) => e.environment.kind === "production");
  const open = isSmall(environments)
    ? lasting
    : production.length > 0
      ? production
      : lasting.slice(0, 1);
  return new Set([
    ...open.map((e) => e.environment.name),
    ...(named ? [named] : []),
  ]);
}
