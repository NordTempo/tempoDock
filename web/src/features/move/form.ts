import type { components } from "../../api/schema";
import type { EnvironmentView, EnvRef } from "../../data/types";

// What the move dialog works out from what is picked and typed in it.

/**
 * What each service that moves is called there: the name typed for it, else
 * its own, with the project it leaves in front when that is taken, or a
 * number behind when that would be too long.
 */
export function newNames(
  going: readonly string[],
  taken: readonly string[],
  project: string,
  typed: Readonly<Record<string, string>>,
): Record<string, string> {
  const free = (name: string) => {
    if (!taken.includes(name)) return name;
    const long = `${project}-${name}`;
    return long.length > 32 ? `${name.slice(0, 30)}-2` : long;
  };
  return Object.fromEntries(
    going.map((name) => [name, typed[name] ?? free(name)]),
  );
}

/** The names no service can come to an environment with. */
export const takenIn = (env: EnvironmentView | undefined) => [
  ...(env?.services ?? []).map((s) => s.service.name),
  ...(env?.archived ?? []).map((s) => s.service.name),
  ...(env?.databases ?? []).map((d) => d.name),
];

/**
 * The environments of a project that services of `from` can move to, and
 * the one they do: the chosen one, else the one with the same name, else
 * the first.
 */
export function placesFor(
  all: readonly EnvironmentView[],
  from: EnvironmentView,
  chosen: string | undefined,
) {
  const places = all.filter(
    (e) =>
      e.environment.kind === from.environment.kind && !e.environment.preview,
  );
  const named = (name: string | undefined) =>
    places.find((e) => e.environment.name === name);
  return {
    places,
    there: named(chosen) ?? named(from.environment.name) ?? places[0],
  };
}

/**
 * The command that does the same. `names` are the new ones, undefined for
 * one that can't be used.
 */
export const moveCli = (
  from: EnvRef,
  to: Partial<EnvRef>,
  names: Readonly<Record<string, string | undefined>>,
  breaks: boolean,
) =>
  [
    "dock service move",
    ...Object.keys(names),
    `-p ${from.project} -e ${from.environment}`,
    `--to ${to.project || "<project>"}/${to.environment || from.environment}`,
    ...Object.entries(names)
      .filter(([old, name]) => old !== name)
      .map(([old, name]) => `--rename ${old}=${name ?? "<name>"}`),
    ...(breaks ? ["--break"] : []),
  ].join(" ");

const and = new Intl.ListFormat("en");
export const list = (names: readonly string[]) => and.format(names);

/** The submit button's words: how many move, and what breaks when they do. */
export function moveLabel(
  count: number,
  breaks: readonly components["schemas"]["ServiceMoveBreak"][],
) {
  if (breaks.length === 0) return `Move ${count}`;
  const losing = [
    ...new Set(breaks.map((b) => b.service).filter((s) => s !== "shared")),
  ];
  if (losing.length === 0) return `Move ${count}, shared variables break`;
  return `Move ${count}, ${list(losing)} ${losing.length > 1 ? "break" : "breaks"}`;
}
