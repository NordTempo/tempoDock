import { useState } from "react";
import { Pressable, StyleSheet, Text, View } from "react-native";
import type { AccessRequest } from "../api/schema.ts";
import { Failure, Muted } from "../ui/kit.tsx";
import { color, mono } from "../ui/theme.ts";
import { owner } from "./owner.ts";

type Change = NonNullable<AccessRequest["changes"]>[number];

const how = { add: "added", update: "changed", remove: "removed" } as const;

/**
 * The variables a request changes: each key and how, with its values
 * behind Show values, which asks for Face ID. The server sends values
 * only to someone who may reveal them there.
 */
export function Changes({ changes }: { changes: Change[] }) {
  const [shown, setShown] = useState(false);
  const [error, setError] = useState<string>();
  const values = changes.some(
    (c) => c.old !== undefined || c.new !== undefined,
  );
  const show = async () => {
    setError(undefined);
    try {
      if (await owner("Show the values")) setShown(true);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };
  return (
    <View style={styles.box}>
      <View style={styles.head}>
        <Muted>Changes</Muted>
        {values && !shown ? (
          <Pressable
            accessibilityRole="button"
            onPress={() => void show()}
            hitSlop={10}
          >
            <Text style={styles.link}>Show values ›</Text>
          </Pressable>
        ) : null}
      </View>
      {error ? <Failure>{error}</Failure> : null}
      {changes.map((c) => (
        <View key={`${c.service ?? ""}/${c.key}`} style={styles.change}>
          <View style={styles.line}>
            <Text style={styles.key} numberOfLines={1}>
              {c.key}
            </Text>
            <Muted>
              {how[c.action]}
              {c.service ? ` on ${c.service}` : ""}
            </Muted>
          </View>
          {shown ? <Values change={c} /> : null}
        </View>
      ))}
    </View>
  );
}

function Values({ change: c }: { change: Change }) {
  if (c.action === "remove") {
    return c.old === undefined ? null : (
      <Text style={[styles.value, styles.gone]} numberOfLines={3}>
        {c.old}
      </Text>
    );
  }
  return (
    <Text style={styles.value} numberOfLines={3}>
      {c.old !== undefined ? (
        <>
          <Text style={styles.old}>{c.old}</Text>
          {" → "}
        </>
      ) : null}
      <Text style={styles.new}>{c.new ?? ""}</Text>
    </Text>
  );
}

const styles = StyleSheet.create({
  box: { marginTop: 18 },
  head: {
    flexDirection: "row",
    justifyContent: "space-between",
    alignItems: "center",
    marginBottom: 4,
  },
  link: { color: color.info, fontSize: 14 },
  change: {
    paddingVertical: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
    borderBottomColor: color.edge,
  },
  line: { flexDirection: "row", justifyContent: "space-between", gap: 10 },
  key: { color: color.fg, fontFamily: mono, fontSize: 14, flex: 1 },
  value: { color: color.mut, fontFamily: mono, fontSize: 13, marginTop: 4 },
  old: { color: color.fail },
  new: { color: color.ok },
  gone: { color: color.fail, textDecorationLine: "line-through" },
});
