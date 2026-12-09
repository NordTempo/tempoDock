import type { Alert } from "../api/schema.ts";
import { type Bucket, sections } from "../inbox/rank.ts";
import { alertTone, place, serviceState } from "../ui/describe.ts";
import { ago, plural } from "../ui/format.ts";
import type { Tone } from "../ui/theme.ts";

/** One Inbox row as the medium widget shows it. */
export type WidgetRow = {
  /** Unique among the rows. */
  key: string;
  title: string;
  where: string;
  color: string;
  age: string;
};

/**
 * What the home screen widgets show, ready to lay out: the widget runtime
 * can't import code, so every word and colour is decided here. It holds
 * only what the Inbox shows (alert titles, projects, counts), never a
 * token, server address or user, since the app writes it to storage the
 * widgets share.
 */
export type InboxSummary = {
  /** The big number, when something needs you. */
  count?: number;
  /** "hurting users", "Nothing needs you", "Sign in to Dock". */
  label: string;
  /** The colour of the count, or of the label without one. */
  color: string;
  /** The line under it: the top alert, or how many services are live. */
  line?: string;
  /** The next section, e.g. "1 waiting on you". */
  aside?: { text: string; color: string };
  /** The Inbox's top rows, for the medium widget. */
  rows: WidgetRow[];
  /** Open alerts beyond the rows. */
  more: number;
  /** "2 servers", or empty for one. */
  servers: string;
  /** When the app last heard from the servers, "09:38". */
  at: string;
  /** The app's colours, for the layout's fixed text and background. */
  ink: Palette;
};

type Facts = Parameters<typeof serviceState>[0];
type Open = Pick<
  Alert,
  | "kind"
  | "severity"
  | "updated_at"
  | "title"
  | "project"
  | "environment"
  | "server"
>;

/** What the app knows when it writes a summary. */
export type SummaryInput = {
  /** Signed-in accounts and the servers they're on. */
  accounts: number;
  servers: number;
  /** Open alerts of every account that answered. */
  alerts: readonly Open[];
  /** Servers whose alerts couldn't be read. */
  unreachable: number;
  /** Every service, when all overviews loaded. */
  services?: readonly Facts[];
  now: Date;
};

/**
 * The colour of each tone, of the page, of text from plain (fg) to faint
 * (sec, mut, dim) and of an empty progress track: theme.ts's in the app.
 */
export type Palette = Record<
  Tone | "page" | "fg" | "sec" | "mut" | "dim" | "track",
  string
>;

const said: Record<Bucket, { one: string; tone: "info" | "fail" | "warn" }> = {
  affected: { one: "hurting users", tone: "fail" },
  waiting: { one: "waiting on you", tone: "info" },
  unaffected: { one: "need a look", tone: "warn" },
};

const urgency: Bucket[] = ["affected", "waiting", "unaffected"];
const inboxOrder: Bucket[] = ["waiting", "affected", "unaffected"];

/** The widgets' summary of every account's Inbox. */
export function summarize(input: SummaryInput, palette: Palette): InboxSummary {
  const at = input.now.toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
  });
  const servers = input.servers > 1 ? plural(input.servers, "server") : "";
  const base = { rows: [], more: 0, servers, at, ink: palette };
  if (input.accounts === 0) {
    return { ...base, label: "Sign in to Dock", color: palette.off, at: "" };
  }

  const grouped = sections(input.alerts);
  const rows = inboxOrder
    .flatMap((bucket) => grouped[bucket].map((alert) => ({ alert, bucket })))
    .map(
      ({ alert, bucket }, n): WidgetRow => ({
        key: `row${n}`,
        title: alert.title,
        where: place(alert),
        color: palette[alertTone(alert, bucket)],
        age: ago(alert.updated_at, input.now.getTime()),
      }),
    );
  const [first, ...others] = urgency.filter((b) => grouped[b].length);
  if (!first) {
    const live = input.services?.filter(
      (s) => serviceState(s).tone === "ok",
    ).length;
    return input.unreachable
      ? {
          ...base,
          label: `Can't reach ${plural(input.unreachable, "server")}`,
          color: palette.warn,
        }
      : {
          ...base,
          label: "Nothing needs you",
          color: palette.ok,
          line:
            live === undefined ? undefined : `${plural(live, "service")} live`,
        };
  }

  const top = grouped[first][0];
  const next = others[0];
  return {
    ...base,
    count: grouped[first].length,
    label: said[first].one,
    color: palette[said[first].tone],
    line: top ? `${top.title} · ${place(top)}` : undefined,
    aside: next && {
      text: `${grouped[next].length} ${said[next].one}`,
      color: palette[said[next].tone],
    },
    rows: rows.slice(0, 3),
    more: Math.max(0, rows.length - 3),
  };
}
