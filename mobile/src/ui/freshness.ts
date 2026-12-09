import { since } from "./format.ts";

type Of = {
  offline: boolean;
  fetching: boolean;
  updatedAt: number;
};

/**
 * The one line a list's top needs about how current it is: "Offline"
 * (with how old the data is when `age`), or, with `age`, how old the data
 * is while it refreshes after more than a minute. Undefined when current.
 */
export function freshness(of: Of, age: boolean, now = Date.now()) {
  const updated = of.updatedAt ? new Date(of.updatedAt).toISOString() : "";
  if (of.offline) {
    return age && updated
      ? `Offline · updated ${since(updated, now)}`
      : "Offline";
  }
  if (age && updated && of.fetching && now - of.updatedAt > 60_000) {
    return `Updated ${since(updated, now)}`;
  }
  return undefined;
}
