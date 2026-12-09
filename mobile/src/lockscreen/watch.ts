import * as SecureStore from "expo-secure-store";
import { useSyncExternalStore } from "react";
import { Platform } from "react-native";
import type { Account } from "../api/accounts.ts";
import { api, list } from "../api/client.ts";
import { color, toneColor } from "../ui/theme.ts";
import { type DeployCard, deployCard, type Watch } from "./deploy.ts";
import type { Palette } from "./summary.ts";
// Extensionless, so the bundler picks widgets.android.tsx on Android.
import { surfaces } from "./widgets";

/** The watched release and the card last shown for it. */
export type Watching = { watch: Watch; card: DeployCard };

/** The app's colours for the lock screen pieces. */
export const palette: Palette = {
  ...toneColor,
  fg: color.fg,
  track: color.edge,
};

const storeKey = "dock.watching";
const listeners = new Set<() => void>();
let current: Watching | null = null;
let restored: Promise<unknown> | undefined;

async function save(next: Watching | null) {
  current = next;
  for (const listener of listeners) listener();
  if (Platform.OS === "web") return;
  if (next) await SecureStore.setItemAsync(storeKey, JSON.stringify(next));
  else await SecureStore.deleteItemAsync(storeKey);
}

/** The watched release, read once from the keychain after a restart. */
export function restoreWatching() {
  restored ??=
    Platform.OS === "web"
      ? Promise.resolve()
      : SecureStore.getItemAsync(storeKey).then((raw) => {
          current = raw ? (JSON.parse(raw) as Watching) : null;
          for (const listener of listeners) listener();
        });
  return restored.then(() => current);
}

/** Whether two watches are of the same release. */
export const same = (a: Watch, b: Watch) =>
  a.account === b.account &&
  a.project === b.project &&
  a.environment === b.environment &&
  a.service === b.service &&
  a.release === b.release;

/** The watched release, for a component. */
export const useWatching = () =>
  useSyncExternalStore(
    (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    () => current,
  );

/** The service's newest releases, which hold the watched one and the live one. */
export const fetchReleases = (account: Account, watch: Watch) =>
  list(
    api(account).GET(
      "/api/v1/projects/{project}/environments/{environment}/services/{service}/releases",
      {
        params: {
          path: {
            project: watch.project,
            environment: watch.environment,
            service: watch.service,
          },
          query: { limit: 20 },
        },
      },
    ),
  );

/** Starts watching a release on the lock screen, replacing any other. */
export async function startWatching(account: Account, watch: Watch) {
  const releases = await fetchReleases(account, watch);
  const card = deployCard(watch, releases, undefined, palette, Date.now());
  if (card.phase !== "running") {
    throw new Error(`Release ${watch.release} ${card.status} already.`);
  }
  await surfaces.startDeploy(card);
  await save({ watch, card });
}

/** Stops watching and removes the card. */
export async function stopWatching() {
  await surfaces.clearDeploy();
  await save(null);
}

/**
 * Moves the watched release's card on from fresh releases: updates it
 * while it runs, ends it on live, failed or stopped, and stops watching
 * when the person dismissed it.
 */
export async function advance(
  watching: Watching,
  releases: Parameters<typeof deployCard>[1],
) {
  if (!current || !same(current.watch, watching.watch)) return;
  const card = deployCard(
    watching.watch,
    releases,
    watching.card,
    palette,
    Date.now(),
  );
  if (card.phase !== "running") {
    await surfaces.endDeploy(card);
    await save(null);
    return;
  }
  if (!(await surfaces.updateDeploy(card))) {
    await save(null);
    return;
  }
  const moved =
    card.step !== watching.card.step || card.serving !== watching.card.serving;
  if (moved) await save({ watch: watching.watch, card });
}
