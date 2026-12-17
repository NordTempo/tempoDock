import * as BackgroundTask from "expo-background-task";
import * as TaskManager from "expo-task-manager";
import { Platform } from "react-native";
import { loadAccounts } from "../api/accounts.ts";
import { api, body, list } from "../api/client.ts";
import { isErrorAlert } from "../inbox/rank.ts";
import { summarize } from "./summary.ts";
import {
  advance,
  fetchReleases,
  palette,
  restoreWatching,
  stopWatching,
} from "./watch.ts";
import { surfaces } from "./widgets";

const task = "dock.lockscreen";

/**
 * Refreshes the widgets and the watched deploy with the app closed: what
 * the app does in front, at most every 15 minutes as the system allows.
 * Tokens are read from the keychain, which opens only while the phone is
 * unlocked, so a refresh while it is locked fails and a later one catches
 * up.
 */
export async function refreshLockscreen() {
  const signedIn = await loadAccounts();
  const accounts = signedIn.filter((a) => !a.platform);
  const alerts = await Promise.allSettled(
    signedIn.map((a) =>
      list(
        api(a).GET("/api/v1/alerts", {
          params: { query: { platform: !!a.platform } },
        }),
      ),
    ),
  );
  const services = await Promise.allSettled(
    accounts.map(async (account) => {
      const client = api(account);
      const projects = await list(client.GET("/api/v1/projects"));
      const overviews = await Promise.all(
        projects.map((p) =>
          body(
            client.GET("/api/v1/projects/{project}/overview", {
              params: { path: { project: p.name } },
            }),
          ),
        ),
      );
      return overviews.flatMap((o) =>
        (o.environments ?? []).flatMap((e) => e.services ?? []),
      );
    }),
  );
  surfaces.showSummary(
    summarize(
      {
        accounts: accounts.length,
        servers: new Set(accounts.map((a) => a.server)).size,
        alerts: alerts.flatMap((r) =>
          r.status === "fulfilled"
            ? r.value.filter((a) => !isErrorAlert(a))
            : [],
        ),
        unreachable: new Set(
          signedIn
            .filter((_, i) => alerts[i]?.status === "rejected")
            .map((a) => a.server),
        ).size,
        services: services.every((r) => r.status === "fulfilled")
          ? services.flatMap((r) => (r.status === "fulfilled" ? r.value : []))
          : undefined,
        now: new Date(),
      },
      palette,
    ),
  );

  const watching = await restoreWatching();
  if (!watching) return;
  const account = accounts.find((a) => a.key === watching.watch.account);
  if (!account) await stopWatching();
  else await advance(watching, await fetchReleases(account, watching.watch));
}

if (Platform.OS !== "web") {
  TaskManager.defineTask(task, async () => {
    try {
      await refreshLockscreen();
      return BackgroundTask.BackgroundTaskResult.Success;
    } catch {
      return BackgroundTask.BackgroundTaskResult.Failed;
    }
  });
}

/** Asks the system to run refreshLockscreen in the background. */
export async function registerRefresh() {
  if (Platform.OS === "web") return;
  if (await TaskManager.isTaskRegisteredAsync(task)) return;
  await BackgroundTask.registerTaskAsync(task, { minimumInterval: 15 });
}
