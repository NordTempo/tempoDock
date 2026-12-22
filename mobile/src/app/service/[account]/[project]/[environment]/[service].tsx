import { Stack, useLocalSearchParams } from "expo-router";
import { ScrollView, StyleSheet, Text, View } from "react-native";
import { releaseWhat } from "../../../../../actions/releases.ts";
import {
  ServiceActions,
  type ServiceRef,
  useReleases,
} from "../../../../../actions/service-actions.tsx";
import { type Account, useAccounts } from "../../../../../api/accounts.ts";
import type { Release } from "../../../../../api/schema.ts";
import { useOverviews } from "../../../../../data/queries.ts";
import { host, serviceState } from "../../../../../ui/describe.ts";
import { ago } from "../../../../../ui/format.ts";
import { Failure, Muted, Row, Section, s } from "../../../../../ui/kit.tsx";
import { color, type Tone, toneColor } from "../../../../../ui/theme.ts";

const releaseStates: Record<Release["status"], { tone: Tone; word: string }> = {
  queued: { tone: "warn", word: "queued" },
  building: { tone: "warn", word: "building" },
  starting: { tone: "warn", word: "starting" },
  health_checking: { tone: "warn", word: "health checking" },
  active: { tone: "ok", word: "active" },
  failed: { tone: "fail", word: "failed" },
  superseded: { tone: "off", word: "replaced" },
  canceled: { tone: "off", word: "canceled" },
};

export default function ServiceScreen() {
  const ref = useLocalSearchParams<{
    account: string;
    project: string;
    environment: string;
    service: string;
  }>();
  const accounts = useAccounts();
  const account = accounts?.find((a) => a.key === ref.account);
  const overviews = useOverviews();
  const overview = overviews.data
    .find(
      (o) => o.account.key === ref.account && o.project.name === ref.project,
    )
    ?.environments?.find((e) => e.environment.name === ref.environment)
    ?.services?.find((svc) => svc.service.name === ref.service);
  const header = (
    <Stack.Screen
      options={{ headerShown: true, title: "", headerBackTitle: "Services" }}
    />
  );

  if (!account || !overview) {
    const failed = overviews.failed.find((f) => f.account.key === ref.account);
    const note =
      !accounts || overviews.pending
        ? "Loading…"
        : !account
          ? "This service's server isn't signed in on this phone."
          : "This service isn't there anymore.";
    return (
      <View style={[s.page, s.list]}>
        {header}
        {failed ? (
          <Failure>{failed.error.message}</Failure>
        ) : (
          <Muted>{note}</Muted>
        )}
      </View>
    );
  }
  const state = serviceState(overview);
  const domain = overview.domains?.find((d) => !d.redirect_to)?.hostname;
  const where = [ref.project, ref.environment, domain]
    .filter(Boolean)
    .join(" · ");
  const server = overview.service.status?.server;
  return (
    <ScrollView style={s.page} contentContainerStyle={s.list}>
      {header}
      <Text style={styles.title}>{ref.service}</Text>
      <Text style={[styles.state, { color: toneColor[state.tone] }]}>
        {state.line}
      </Text>
      <Muted>{where}</Muted>
      {server ? (
        <Muted>
          on {server} · {host(account.server)}
        </Muted>
      ) : null}
      <ServiceActions account={account} service={ref} />
      <Releases account={account} service={ref} />
    </ScrollView>
  );
}

function Releases({
  account,
  service,
}: {
  account: Account;
  service: ServiceRef;
}) {
  const releases = useReleases(account, service);
  if (releases.error) return <Failure>{releases.error.message}</Failure>;
  const latest = (releases.data ?? []).slice(0, 8);
  if (!latest.length) return null;
  return (
    <>
      <Section>Releases</Section>
      {latest.map((r) => (
        <Row
          key={r.id}
          tone={releaseStates[r.status].tone}
          title={`${r.number} ${releaseStates[r.status].word}`}
          sub={releaseWhat(r)}
          right={ago(r.created_at)}
        />
      ))}
    </>
  );
}

const styles = StyleSheet.create({
  title: { color: color.fg, fontSize: 28, fontWeight: "700", marginTop: 8 },
  state: { fontSize: 16, marginTop: 2, marginBottom: 6 },
});
