import { Platform } from "react-native";

/** Dock's style A colours (web/src/index.css), for every screen. */
export const color = {
  page: "#000",
  panel: "#0b0b0c",
  sel: "#1c1c1f",
  line: "#1f1f22",
  soft: "#161618",
  edge: "#2c2c30",
  fg: "#fafafa",
  sec: "#e4e4e7",
  mut: "#b9b9c1",
  off: "#8b8b94",
  ok: "#4ade80",
  warn: "#fbbf24",
  warnText: "#fcd77a",
  fail: "#f87171",
  info: "#93c5fd",
  failBg: "#26120f",
  failEdge: "#4a2020",
  warnBg: "#2a2210",
  warnEdge: "#3a2f12",
  okBg: "#14261b",
  okEdge: "#1f3b29",
  infoBg: "#1e293b",
  infoEdge: "#1e3a5f",
} as const;

/** The monospace font for ids, commands and logs. */
export const mono = Platform.select({
  ios: "Menlo",
  android: "monospace",
  default: "ui-monospace, Menlo, monospace",
});

/** Status a dot, tag or number shows. */
export type Tone = "ok" | "warn" | "fail" | "info" | "off";

export const toneColor: Record<Tone, string> = {
  ok: color.ok,
  warn: color.warn,
  fail: color.fail,
  info: color.info,
  off: "#5e5e66",
};
