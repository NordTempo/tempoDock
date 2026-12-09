import type { ReactNode } from "react";
import {
  Pressable,
  type PressableProps,
  StyleSheet,
  Text,
  type TextProps,
  View,
} from "react-native";
import { color, type Tone, toneColor } from "./theme.ts";

/** A screen's large title, with something small on its right. */
export function Title({
  children,
  aside,
}: {
  children: string;
  aside?: ReactNode;
}) {
  return (
    <View style={s.title}>
      <Text style={s.titleText}>{children}</Text>
      {aside}
    </View>
  );
}

/** The small bordered label next to a title (server count, total). */
export const Chip = ({ children }: { children: ReactNode }) => (
  <Text style={s.chip}>{children}</Text>
);

/** A section heading in a list, optionally coloured by tone. */
export const Section = ({
  children,
  tone,
}: {
  children: string;
  tone?: Tone;
}) => (
  <Text style={[s.section, tone && { color: toneColor[tone] }]}>
    {children}
  </Text>
);

/** A status dot. */
export const Dot = ({ tone }: { tone: Tone }) => (
  <View style={[s.dot, { backgroundColor: toneColor[tone] }]} />
);

/** Secondary text: places, times, counts. */
export const Muted = ({ style, ...props }: TextProps) => (
  <Text {...props} style={[s.muted, style]} />
);

/**
 * One list row: a dot, a title with a line under it, and something on the
 * right. Pressable when given onPress.
 */
export function Row({
  tone,
  title,
  sub,
  right,
  onPress,
}: {
  tone?: Tone;
  title: ReactNode;
  sub?: ReactNode;
  right?: ReactNode;
  onPress?: PressableProps["onPress"];
}) {
  return (
    <Pressable
      onPress={onPress}
      disabled={!onPress}
      accessibilityRole={onPress ? "button" : undefined}
      style={({ pressed }) => [
        s.row,
        pressed && { backgroundColor: color.panel },
      ]}
    >
      {tone ? <Dot tone={tone} /> : null}
      <View style={s.grow}>
        <Text style={s.rowTitle}>{title}</Text>
        {sub ? <Muted>{sub}</Muted> : null}
      </View>
      {typeof right === "string" ? (
        <Muted style={s.right}>{right}</Muted>
      ) : (
        right
      )}
    </Pressable>
  );
}

/** A full-width button; primary is white on black. */
export function Button({
  label,
  onPress,
  primary,
  disabled,
}: {
  label: string;
  onPress: () => void;
  primary?: boolean;
  disabled?: boolean;
}) {
  return (
    <Pressable
      accessibilityRole="button"
      onPress={onPress}
      disabled={disabled}
      style={({ pressed }) => [
        s.button,
        primary && s.primary,
        (pressed || disabled) && { opacity: 0.6 },
      ]}
    >
      <Text style={[s.buttonText, primary && { color: "#000" }]}>{label}</Text>
    </Pressable>
  );
}

/** Text that says what went wrong, in the failure colour. */
export const Failure = ({ children }: { children: ReactNode }) => (
  <Text style={s.failure}>{children}</Text>
);

/** Shared styles for screens that lay out their own blocks. */
export const s = StyleSheet.create({
  page: { flex: 1, backgroundColor: color.page },
  list: { paddingHorizontal: 18, paddingBottom: 32 },
  title: {
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "space-between",
    paddingTop: 6,
    paddingBottom: 8,
  },
  titleText: {
    color: color.fg,
    fontSize: 30,
    fontWeight: "700",
    flexShrink: 1,
  },
  chip: {
    color: color.mut,
    fontSize: 13,
    borderWidth: 1,
    borderColor: color.edge,
    borderRadius: 6,
    paddingHorizontal: 8,
    paddingVertical: 3,
    overflow: "hidden",
  },
  section: { color: color.mut, fontSize: 14, marginTop: 18, marginBottom: 2 },
  dot: { width: 8, height: 8, borderRadius: 4, marginTop: 7 },
  row: {
    flexDirection: "row",
    alignItems: "flex-start",
    gap: 10,
    paddingVertical: 11,
    borderBottomWidth: StyleSheet.hairlineWidth,
    borderBottomColor: color.edge,
  },
  grow: { flex: 1, minWidth: 0 },
  rowTitle: { color: color.fg, fontSize: 16, fontWeight: "500" },
  muted: { color: color.mut, fontSize: 14 },
  right: { textAlign: "right" },
  button: {
    minHeight: 48,
    paddingVertical: 12,
    paddingHorizontal: 16,
    borderRadius: 10,
    borderWidth: 1,
    borderColor: color.edge,
    alignItems: "center",
    justifyContent: "center",
  },
  primary: { backgroundColor: color.fg, borderColor: color.fg },
  buttonText: { color: color.fg, fontSize: 16, fontWeight: "600" },
  failure: { color: color.fail, fontSize: 14, marginTop: 8 },
});
