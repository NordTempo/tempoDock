import { router } from "expo-router";
import { useState } from "react";
import {
  RefreshControl,
  ScrollView,
  StyleSheet,
  TextInput,
  View,
} from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import { useAccounts } from "../../api/accounts.ts";
import { useOverviews } from "../../data/queries.ts";
import { host, serviceState } from "../../ui/describe.ts";
import { Chip, Failure, Row, Section, s, Title } from "../../ui/kit.tsx";
import { color } from "../../ui/theme.ts";

export default function Services() {
  const accounts = useAccounts() ?? [];
  const overviews = useOverviews();
  const [query, setQuery] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const many = accounts.length > 1;
  const needle = query.trim().toLowerCase();

  const groups = overviews.data.flatMap((o) =>
    (o.environments ?? []).map((env) => {
      const label = `${o.project.name} · ${env.environment.name}`;
      const services = (env.services ?? []).filter(
        (svc) =>
          !needle ||
          `${label} ${svc.service.name}`.toLowerCase().includes(needle),
      );
      return {
        key: `${o.account.key}/${o.project.name}/${env.environment.name}`,
        params: {
          account: o.account.key,
          project: o.project.name,
          environment: env.environment.name,
        },
        label: many ? `${label} · ${host(o.account.server)}` : label,
        services,
      };
    }),
  );
  const total = overviews.data
    .flatMap((o) => o.environments ?? [])
    .reduce((n, e) => n + (e.services?.length ?? 0), 0);

  const refresh = async () => {
    setRefreshing(true);
    await overviews.refetch();
    setRefreshing(false);
  };

  return (
    <SafeAreaView style={s.page} edges={["top"]}>
      <ScrollView
        contentContainerStyle={s.list}
        keyboardShouldPersistTaps="handled"
        refreshControl={
          <RefreshControl
            refreshing={refreshing}
            onRefresh={refresh}
            tintColor={color.mut}
          />
        }
      >
        <Title aside={<Chip>{total}</Chip>}>Services</Title>
        <TextInput
          value={query}
          onChangeText={setQuery}
          placeholder="Search services"
          placeholderTextColor={color.mut}
          autoCapitalize="none"
          autoCorrect={false}
          clearButtonMode="while-editing"
          style={styles.search}
        />
        {overviews.failed.map(({ account, error }) => (
          <Failure key={account.key}>
            {host(account.server)}: {error.message}
          </Failure>
        ))}
        {groups.map((g) =>
          g.services.length ? (
            <View key={g.key}>
              <Section>{g.label}</Section>
              {g.services.map((svc) => {
                const state = serviceState(svc);
                return (
                  <Row
                    key={svc.service.id}
                    tone={state.tone}
                    title={svc.service.name}
                    sub={state.line}
                    onPress={() =>
                      router.push({
                        pathname:
                          "/service/[account]/[project]/[environment]/[service]",
                        params: { ...g.params, service: svc.service.name },
                      })
                    }
                  />
                );
              })}
            </View>
          ) : null,
        )}
      </ScrollView>
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  search: {
    height: 44,
    borderRadius: 12,
    backgroundColor: "#141416",
    borderWidth: 1,
    borderColor: color.edge,
    color: color.fg,
    paddingHorizontal: 14,
    fontSize: 16,
    marginBottom: 4,
  },
});
