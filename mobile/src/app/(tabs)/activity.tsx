import { useState } from "react";
import {
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import { useAccounts } from "../../api/accounts.ts";
import type { AuditEvent } from "../../api/schema.ts";
import { useActivity } from "../../data/queries.ts";
import { host } from "../../ui/describe.ts";
import { ago } from "../../ui/format.ts";
import { Failure, Row, s, Title } from "../../ui/kit.tsx";
import { color } from "../../ui/theme.ts";

const filters = {
  All: () => true,
  Deploys: (e: AuditEvent) => e.action.startsWith("release."),
  Agents: (e: AuditEvent) => e.actor_kind === "token",
} as const;

type Filter = keyof typeof filters;

export default function Activity() {
  const accounts = useAccounts() ?? [];
  const activity = useActivity();
  const [filter, setFilter] = useState<Filter>("All");
  const [refreshing, setRefreshing] = useState(false);
  const many = accounts.length > 1;
  const events = activity.data
    .filter(filters[filter])
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));

  const refresh = async () => {
    setRefreshing(true);
    await activity.refetch();
    setRefreshing(false);
  };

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
        <Title>Activity</Title>
        <View style={styles.chips}>
          {(Object.keys(filters) as Filter[]).map((f) => (
            <Pressable
              key={f}
              accessibilityRole="button"
              accessibilityState={{ selected: f === filter }}
              onPress={() => setFilter(f)}
              style={[styles.chip, f === filter && styles.on]}
            >
              <Text
                style={[styles.chipText, f === filter && { color: "#000" }]}
              >
                {f}
              </Text>
            </Pressable>
          ))}
        </View>
        {activity.failed.map(({ account, error }) => (
          <Failure key={account.key}>
            {host(account.server)}: {error.message}
          </Failure>
        ))}
        {events.map((e) => (
          <Row
            key={`${e.account.key}/${e.id}`}
            title={e.summary}
            sub={[
              e.actor,
              e.project,
              e.environment,
              many ? host(e.account.server) : "",
            ]
              .filter(Boolean)
              .join(" · ")}
            right={ago(e.created_at)}
          />
        ))}
      </ScrollView>
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  chips: { flexDirection: "row", gap: 6, marginBottom: 6 },
  chip: {
    borderWidth: 1,
    borderColor: color.edge,
    borderRadius: 999,
    paddingHorizontal: 12,
    paddingVertical: 5,
  },
  on: { backgroundColor: color.fg, borderColor: color.fg },
  chipText: { color: color.mut, fontSize: 14 },
});
