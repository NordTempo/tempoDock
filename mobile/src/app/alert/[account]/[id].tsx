import * as Clipboard from "expo-clipboard";
import { useLocalSearchParams } from "expo-router";
import { ScrollView, StyleSheet, Text, View } from "react-native";
import { useAccounts } from "../../../api/accounts.ts";
import { useOpenAlerts, useRecentlyResolved } from "../../../data/queries.ts";
import { bucket } from "../../../inbox/rank.ts";
import { host, place } from "../../../ui/describe.ts";
import { ago, since } from "../../../ui/format.ts";
import { Button, Failure, Muted, s } from "../../../ui/kit.tsx";
import { color, mono } from "../../../ui/theme.ts";

const label = {
  waiting: ["Waiting on you", color.info, color.infoBg, color.infoEdge],
  affected: ["Users affected", color.fail, color.failBg, color.failEdge],
  unaffected: ["Nobody affected", color.warnText, color.warnBg, color.warnEdge],
} as const;

export default function AlertScreen() {
  const { account, id } = useLocalSearchParams<{
    account: string;
    id: string;
  }>();
  const accounts = useAccounts();
  const open = useOpenAlerts();
  const resolved = useRecentlyResolved();
  const alert = [...open.data, ...resolved.data].find(
    (a) => a.account.key === account && String(a.id) === id,
  );
  if (!alert) {
    const failed = [...open.failed, ...resolved.failed].find(
      (f) => f.account.key === account,
    );
    const note = !accounts
      ? "Loading…"
      : !accounts.some((a) => a.key === account)
        ? "This alert's server isn't signed in on this phone."
        : open.pending || resolved.pending
          ? "Loading…"
          : "This alert isn't open anymore.";
    return (
      <View style={[s.page, s.list]}>
        {failed ? (
          <Failure>{failed.error.message}</Failure>
        ) : (
          <Muted>{note}</Muted>
        )}
      </View>
    );
  }
  const [text, fg, bg, edge] = alert.resolved_at
    ? (["Resolved", color.ok, color.okBg, color.okEdge] as const)
    : label[bucket(alert)];
  const facts: [string, string | undefined][] = [
    ["Service", alert.service],
    ["Server", alert.server],
    [
      "Release",
      alert.target?.release ? String(alert.target.release) : undefined,
    ],
    ["Opened", since(alert.opened_at)],
    ["Times", alert.count > 1 ? String(alert.count) : undefined],
    ["On", host(alert.account.server)],
  ];
  const command = alert.command;
  return (
    <ScrollView style={s.page} contentContainerStyle={s.list}>
      <View style={styles.head}>
        <Text
          style={[
            styles.tag,
            { color: fg, backgroundColor: bg, borderColor: edge },
          ]}
        >
          {text}
        </Text>
        <Muted>{ago(alert.updated_at)}</Muted>
      </View>
      <Text style={styles.title}>{alert.title}</Text>
      <Muted>{place(alert)}</Muted>
      {alert.message ? (
        <Text style={styles.message}>{alert.message}</Text>
      ) : null}
      <View style={styles.facts}>
        {facts.map(([k, v]) =>
          v ? (
            <View key={k} style={styles.fact}>
              <Muted style={styles.key}>{k}</Muted>
              <Text style={styles.value}>{v}</Text>
            </View>
          ) : null,
        )}
      </View>
      {command ? (
        <>
          <Text style={styles.command}>{command}</Text>
          <Button
            label="Copy command"
            onPress={() => void Clipboard.setStringAsync(command)}
          />
        </>
      ) : null}
    </ScrollView>
  );
}

const styles = StyleSheet.create({
  head: { flexDirection: "row", alignItems: "center", gap: 8, marginTop: 8 },
  tag: {
    fontSize: 12,
    borderWidth: 1,
    borderRadius: 4,
    paddingHorizontal: 6,
    paddingVertical: 1,
    overflow: "hidden",
  },
  title: {
    color: color.fg,
    fontSize: 24,
    fontWeight: "600",
    marginTop: 8,
    marginBottom: 4,
  },
  message: { color: color.sec, fontSize: 16, marginTop: 14, lineHeight: 22 },
  facts: { marginTop: 14, gap: 6, marginBottom: 18 },
  fact: { flexDirection: "row", gap: 14 },
  key: { width: 70 },
  value: { color: color.fg, fontSize: 14, flex: 1 },
  command: {
    color: color.sec,
    fontFamily: mono,
    fontSize: 12,
    backgroundColor: color.panel,
    borderColor: color.line,
    borderWidth: 1,
    borderRadius: 10,
    padding: 10,
    marginBottom: 10,
  },
});
