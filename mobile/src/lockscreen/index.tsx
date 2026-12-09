import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import {
  Alert,
  AppState,
  PermissionsAndroid,
  Platform,
  Pressable,
  Text,
} from "react-native";
import { useAccounts } from "../api/accounts.ts";
import type { QueueItem } from "../api/schema.ts";
import {
  type From,
  keyOf,
  useOpenAlerts,
  useOverviews,
} from "../data/queries.ts";
import { Muted, s } from "../ui/kit.tsx";
import { color } from "../ui/theme.ts";
import type { Watch } from "./deploy.ts";
import { registerRefresh } from "./refresh.ts";
import { summarize } from "./summary.ts";
import {
  advance,
  fetchReleases,
  palette,
  restoreWatching,
  same,
  startWatching,
  stopWatching,
  useWatching,
} from "./watch.ts";
import { surfaces } from "./widgets";

/**
 * Keeps the home screen widgets and the watched deploy in step with what
 * the app shows, and asks for background refreshes. Mount it once, inside
 * the query client.
 */
export function Lockscreen() {
  useEffect(() => {
    const restore = () => void restoreWatching().catch(() => undefined);
    restore();
    void registerRefresh().catch(() => undefined);
    const sub = AppState.addEventListener("change", (state) => {
      if (state === "active") restore();
    });
    return () => sub.remove();
  }, []);
  useSummary();
  useFollow();
  return null;
}

function useSummary() {
  const accounts = useAccounts();
  const open = useOpenAlerts();
  const overviews = useOverviews();
  const last = useRef("");
  useEffect(() => {
    if (!accounts || (accounts.length && open.pending)) return;
    const summary = summarize(
      {
        accounts: accounts.length,
        servers: new Set(accounts.map((a) => a.server)).size,
        alerts: open.data,
        unreachable: new Set(open.failed.map((f) => f.account.server)).size,
        services:
          overviews.pending || overviews.failed.length
            ? undefined
            : overviews.data
                .flatMap((o) => o.environments ?? [])
                .flatMap((e) => e.services ?? []),
        now: new Date(),
      },
      palette,
    );
    const key = JSON.stringify(summary);
    if (key === last.current) return;
    last.current = key;
    surfaces.showSummary(summary);
  });
}

function useFollow() {
  const watching = useWatching();
  const accounts = useAccounts();
  const account = watching
    ? accounts?.find((a) => a.key === watching.watch.account)
    : undefined;
  const releases = useQuery({
    queryKey:
      account && watching ? keyOf("watch", account, watching.watch) : ["watch"],
    queryFn: () =>
      account && watching ? fetchReleases(account, watching.watch) : [],
    enabled: !!account,
    refetchInterval: 5000,
    staleTime: 0,
  });
  useEffect(() => {
    if (accounts && watching && !account) void stopWatching();
  }, [accounts, watching, account]);
  useEffect(() => {
    if (!watching || !releases.data || !releases.dataUpdatedAt) return;
    void advance(watching, releases.data).catch(() => undefined);
  }, [watching, releases.data, releases.dataUpdatedAt]);
}

/**
 * The Watch toggle on a running release's row: shows the release on the
 * lock screen until it is live or failed. Shows `fallback` where it can't
 * (the web build, or a release without its place).
 */
export function WatchButton({
  item,
  fallback,
}: {
  item: From<QueueItem>;
  fallback: string;
}) {
  const watching = useWatching();
  const { project, environment, service, release } = item;
  if (
    Platform.OS === "web" ||
    !project ||
    !environment ||
    !service ||
    release === undefined
  ) {
    return <Muted style={s.right}>{fallback}</Muted>;
  }
  const watch: Watch = {
    account: item.account.key,
    project,
    environment,
    service,
    release,
  };
  const on = !!watching && same(watching.watch, watch);
  const press = async () => {
    try {
      if (on) return await stopWatching();
      if (Platform.OS === "android" && Platform.Version >= 33) {
        const answer = await PermissionsAndroid.request(
          PermissionsAndroid.PERMISSIONS.POST_NOTIFICATIONS,
        );
        if (answer !== "granted") {
          throw new Error("Allow notifications for Dock to watch a deploy.");
        }
      }
      await startWatching(item.account, watch);
    } catch (error) {
      Alert.alert(
        "Can't watch this deploy",
        error instanceof Error ? error.message : String(error),
      );
    }
  };
  return (
    <Pressable
      onPress={press}
      accessibilityRole="button"
      accessibilityLabel={on ? "Stop watching" : "Watch on the lock screen"}
      style={{
        borderWidth: 1,
        borderColor: on ? color.okEdge : color.edge,
        borderRadius: 8,
        paddingHorizontal: 10,
        paddingVertical: 5,
      }}
    >
      <Text style={{ color: on ? color.ok : color.fg, fontSize: 13 }}>
        {on ? "Watching" : "Watch"}
      </Text>
    </Pressable>
  );
}
