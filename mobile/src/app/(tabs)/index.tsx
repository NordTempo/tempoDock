import { router } from "expo-router";
import { useState } from "react";
import { RefreshControl, ScrollView, Text, View } from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import { useAccounts } from "../../api/accounts.ts";
import type { Alert } from "../../api/schema.ts";
import {
  type From,
  useDeploysToday,
  useOpenAlerts,
  useOverviews,
  useRecentlyResolved,
  useRunning,
} from "../../data/queries.ts";
import { type Bucket, sections } from "../../inbox/rank.ts";
import { WatchButton } from "../../lockscreen";
import { alertTone, host, place, serviceState } from "../../ui/describe.ts";
import { ago, plural } from "../../ui/format.ts";
import { Chip, Failure, Muted, Row, Section, s, Title } from "../../ui/kit.tsx";
import { color } from "../../ui/theme.ts";

const headings: Record<Bucket, { label: string; tone?: "fail" }> = {
  waiting: { label: "Waiting on you" },
  affected: { label: "Users affected", tone: "fail" },
  unaffected: { label: "Nobody affected" },
};

export default function Inbox() {
  const accounts = useAccounts() ?? [];
  const open = useOpenAlerts();
  const running = useRunning();
  const resolved = useRecentlyResolved();
  const deploys = useDeploysToday();
  const overviews = useOverviews();
  const [refreshing, setRefreshing] = useState(false);
  const many = accounts.length > 1;
  const servers = new Set(accounts.map((a) => a.server)).size;
  const grouped = sections(open.data);
  const quiet =
    !open.pending && open.failed.length === 0 && open.data.length === 0;

  const refresh = async () => {
    setRefreshing(true);
    await Promise.all([
      open.refetch(),
      running.refetch(),
      resolved.refetch(),
      deploys.refetch(),
      overviews.refetch(),
    ]);
    setRefreshing(false);
  };
  const where = (a: From<Alert>) => {
    const at = a.account.platform ? `${place(a)} · platform` : place(a);
    return many ? `${at} · ${host(a.account.server)}` : at;
  };
  const resolvedToday = [...resolved.data].sort(
    (a, b) => Date.parse(b.resolved_at ?? "") - Date.parse(a.resolved_at ?? ""),
  );

  return (
    <SafeAreaView style={s.page} edges={["top"]}>
      <ScrollView
        contentContainerStyle={s.list}
        refreshControl={
          <RefreshControl
            refreshing={refreshing}
            onRefresh={refresh}
            tintColor={color.mut}
          />
        }
      >
        <Title aside={<Chip>{plural(servers, "server")}</Chip>}>Inbox</Title>
        {open.failed.map(({ account, error }) => (
          <Failure key={account.key}>
            {host(account.server)}: {error.message}
          </Failure>
        ))}
        {quiet ? (
          <Calm
            services={
              overviews.pending || overviews.failed.length
                ? undefined
                : overviews.data
                    .flatMap((o) => o.environments ?? [])
                    .flatMap((e) => e.services ?? [])
            }
          />
        ) : null}
        {(Object.keys(headings) as Bucket[]).map((bucket) =>
          grouped[bucket].length ? (
            <View key={bucket}>
              <Section tone={headings[bucket].tone}>
                {headings[bucket].label}
              </Section>
              {grouped[bucket].map((alert) => (
                <Row
                  key={`${alert.account.key}/${alert.id}`}
                  tone={alertTone(alert, bucket)}
                  title={alert.title}
                  sub={where(alert)}
                  right={ago(alert.updated_at)}
                  onPress={() =>
                    router.push({
                      pathname: "/alert/[account]/[id]",
                      params: {
                        account: alert.account.key,
                        id: String(alert.id),
                      },
                    })
                  }
                />
              ))}
            </View>
          ) : null,
        )}
        {running.data.length ? (
          <>
            <Section>Running</Section>
            {running.data.map((item) => (
              <Row
                key={`${item.account.key}/${item.project}/${item.environment}/${item.service}/${item.release}`}
                tone="warn"
                title={`${item.service}: release ${item.release} ${(item.status ?? "queued").replace("_", " ")}`}
                sub={`${item.project} · ${item.environment}`}
                right={
                  <WatchButton
                    item={item}
                    fallback={ago(item.since || item.queued_at)}
                  />
                }
              />
            ))}
          </>
        ) : null}
        {quiet && !deploys.pending && !deploys.failed.length ? (
          <Today deploys={deploys.data} />
        ) : null}
        {resolvedToday.length ? (
          <>
            <Section>Resolved today</Section>
            {resolvedToday.map((alert) => (
              <Row
                key={`${alert.account.key}/${alert.id}`}
                tone="off"
                title={alert.title}
                sub={where(alert)}
                right={alert.resolved_at ? ago(alert.resolved_at) : undefined}
              />
            ))}
          </>
        ) : null}
      </ScrollView>
    </SafeAreaView>
  );
}

/** The quiet Inbox; `services` is undefined while their states are unknown. */
function Calm({
  services,
}: {
  services?: Parameters<typeof serviceState>[0][];
}) {
  const live = services?.filter((o) => serviceState(o).tone === "ok").length;
  return (
    <View
      style={{
        paddingVertical: 20,
        borderBottomWidth: 1,
        borderBottomColor: color.line,
      }}
    >
      <Text style={{ color: color.fg, fontSize: 22, fontWeight: "600" }}>
        <Text style={{ color: color.ok }}>✓</Text> Nothing needs you
      </Text>
      {live === undefined ? null : (
        <Muted style={{ marginTop: 4 }}>{plural(live, "service")} live.</Muted>
      )}
    </View>
  );
}

function Today({ deploys }: { deploys: { actor_kind: string }[] }) {
  const agents = deploys.filter((d) => d.actor_kind === "token").length;
  return (
    <>
      <Section>Today</Section>
      <Row
        title={plural(deploys.length, "deploy")}
        right={agents ? `${agents} by agents` : undefined}
      />
    </>
  );
}
