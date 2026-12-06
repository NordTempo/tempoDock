/**
 * shots.ts --check's judgement, as pure functions: which of a page's
 * events are findings (`classify`), and its main region as a short text
 * outline (`outline`, from Chrome's accessibility tree). Tested in
 * check.unit.test.ts.
 */

/** Something a page reported while it loaded. */
export type PageEvent =
  | { kind: "console"; level: string; text: string }
  | { kind: "exception"; text: string }
  | { kind: "response"; method: string; url: string; status: number }
  | {
      kind: "failed";
      method: string;
      url: string;
      error: string;
      canceled: boolean;
    }
  /** Not done loading in time: a request, or the page's load event, its
   * network going quiet (500 ms without a request) or its fonts. */
  | {
      kind: "pending";
      method?: string;
      url?: string;
      what?: "load" | "quiet" | "fonts";
    }
  /** The app showed its "Not found" page (marked data-not-found) in
   * place of the route's. */
  | { kind: "notFound" }
  | {
      kind: "a11y";
      /** unnamed: a control, field or image with no name; mismatch: a
       * control whose name leaves out the words it shows. */
      rule: "unnamed" | "mismatch";
      role: string;
      name: string;
      shows: string;
      /** The nearest named landmark, form or group around it. */
      within: string;
      /** How many more of the same rule and role the page has. */
      more: number;
    };

/**
 * What --check prints: an error fails the route (FAIL:), a warning is
 * shown (warn:) but doesn't, as for a 4xx the page may expect (a 404 is
 * how some APIs say "none").
 */
export type Finding = {
  level: "error" | "warn";
  kind: PageEvent["kind"];
  text: string;
};

const oneLine = (s: string, max = 200) => {
  const line = s.split("\n")[0]?.trim() ?? "";
  return line.length > max ? `${line.slice(0, max - 1)}…` : line;
};

/** url's path and query when it is on origin, else the whole url. */
const where = (url: string, origin: string) =>
  oneLine(url.startsWith(origin) ? url.slice(origin.length) || "/" : url, 160);

/**
 * The finding an event is, or undefined for one that isn't. Errors:
 * console errors, uncaught exceptions, 5xx responses, requests that
 * failed (not ones the page canceled, as navigating does) and
 * accessibility problems (a11y). Warnings: 4xx responses.
 */
export function classify(e: PageEvent, origin: string): Finding | undefined {
  switch (e.kind) {
    case "console":
      return e.level === "error" || e.level === "assert"
        ? { level: "error", kind: e.kind, text: `console: ${oneLine(e.text)}` }
        : undefined;
    case "exception":
      return {
        level: "error",
        kind: e.kind,
        text: `exception: ${oneLine(e.text)}`,
      };
    case "response":
      return e.status >= 400
        ? {
            level: e.status >= 500 ? "error" : "warn",
            kind: e.kind,
            text: `${e.method} ${where(e.url, origin)} ${e.status}`,
          }
        : undefined;
    case "failed":
      return e.canceled || e.error === "net::ERR_ABORTED"
        ? undefined
        : {
            level: "error",
            kind: e.kind,
            text: `${e.method} ${where(e.url, origin)} ${e.error}`,
          };
    case "pending":
      return {
        level: "error",
        kind: e.kind,
        text: `still loading: ${
          e.url
            ? `${e.method} ${where(e.url, origin)} after 15s`
            : e.what === "quiet"
              ? "the network never went quiet in 15s"
              : e.what === "fonts"
                ? "fonts after 5s"
                : "no load event in 15s"
        }`,
      };
    case "notFound":
      return {
        level: "error",
        kind: e.kind,
        text: "not found: the app shows its Not found page here",
      };
    case "a11y": {
      const more = e.more ? ` (+${e.more} more)` : "";
      const within = e.within ? ` in "${oneLine(e.within, 60)}"` : "";
      return {
        level: "error",
        kind: e.kind,
        text:
          e.rule === "unnamed"
            ? `a11y: ${e.role} with no name${within}${more}`
            : `a11y: ${e.role} "${oneLine(e.name, 60)}" shows "${oneLine(e.shows, 60)}"${within}${more}: its name should contain what it shows`,
      };
    }
  }
}

/**
 * A console call's text as DevTools shows it: a format string's %s, %d,
 * %i, %f, %o and %O take the next arguments and %c drops one (styles);
 * the rest follow, space separated.
 */
export function consoleText(
  args: { value?: unknown; description?: string }[],
): string {
  const show = (a?: { value?: unknown; description?: string }) =>
    a === undefined
      ? ""
      : a.description !== undefined
        ? a.description
        : typeof a.value === "string"
          ? a.value
          : JSON.stringify(a.value);
  const [first, ...rest] = args;
  if (typeof first?.value !== "string") return args.map(show).join(" ");
  const text = first.value.replace(/%([sdifoOc%])/g, (m, f: string) => {
    if (f === "%") return "%";
    if (rest.length === 0) return m;
    const arg = rest.shift();
    return f === "c" ? "" : show(arg);
  });
  return [text, ...rest.map(show)].join(" ");
}

/** The findings among events, each once, in order. */
export function findings(events: PageEvent[], origin: string): Finding[] {
  const seen = new Set<string>();
  return events.flatMap((e) => {
    const f = classify(e, origin);
    if (!f || seen.has(f.text)) return [];
    seen.add(f.text);
    return [f];
  });
}

/** A node of Chrome's accessibility tree (Accessibility.getFullAXTree), the parts outline reads. */
export type AxNode = {
  nodeId: string;
  ignored?: boolean;
  role?: { value?: unknown };
  name?: { value?: unknown };
  value?: { value?: unknown };
  properties?: { name: string; value: { value?: unknown } }[];
  childIds?: string[];
};

/** A line before merging: its depth, its kind and its text. */
type Item = {
  depth: number;
  role: string;
  text: string;
  /** For text: the element it is in, and the list item, row or cell. */
  parent?: string;
  block?: string;
};

/** Containers that get a line of their own and indent what they hold. */
const landmarks = new Set([
  "main",
  "navigation",
  "region",
  "search",
  "complementary",
  "banner",
  "contentinfo",
  "dialog",
  "alertdialog",
]);
/** Controls shown by name, several in a row on one line. */
const controls = new Set([
  "link",
  "button",
  "tab",
  "menuitem",
  "menuitemcheckbox",
  "menuitemradio",
  "option",
  "checkbox",
  "switch",
  "radio",
]);
const fields = new Set([
  "textbox",
  "searchbox",
  "combobox",
  "spinbutton",
  "slider",
  "listbox",
]);
const tables = new Set(["table", "grid", "treegrid"]);
/** Shown as their text: a paragraph, a live message. */
const prose = new Set(["paragraph", "alert", "status", "note", "blockquote"]);
/** Text in one of these never runs on into the next one's. */
const blocks = new Set(["listitem", "row", "cell", "gridcell", "article"]);

const str = (v: unknown) =>
  typeof v === "string" || typeof v === "number" ? String(v) : "";
const clip = (s: string, max: number) =>
  s.length > max ? `${s.slice(0, max - 1)}…` : s;

/**
 * The main region of a page as at most `max` lines of text: landmarks
 * (indenting what they hold), headings, controls by name (a run of links
 * or buttons on one line), form fields with their values, tables as their
 * header and row count, and the text between them. Open dialogs and
 * alerts outside main follow it. nodes is getFullAXTree's list, root
 * first.
 */
export function outline(nodes: AxNode[], max = 60): string[] {
  const byId = new Map(nodes.map((n) => [n.nodeId, n]));
  const role = (n: AxNode) => str(n.role?.value);
  const name = (n: AxNode) => str(n.name?.value).replace(/\s+/g, " ").trim();
  const prop = (n: AxNode, p: string) =>
    n.properties?.find((x) => x.name === p)?.value.value;
  const kids = (n: AxNode) =>
    (n.childIds ?? []).flatMap((id) => byId.get(id) ?? []);

  /** n's own text: its name, else its text nodes' (inline pieces joined as rendered). */
  const textOf = (n: AxNode): string => {
    const own = name(n);
    if (own) return own;
    const pieces: { text: string; parent?: string }[] = [];
    const visit = (x: AxNode, parent: string) => {
      if (role(x) === "StaticText") {
        pieces.push({ text: str(x.name?.value), parent });
      } else for (const k of kids(x)) visit(k, x.nodeId);
    };
    visit(n, "");
    return joinText(pieces);
  };

  const holdsControl = (n: AxNode): boolean =>
    kids(n).some(
      (k) => controls.has(role(k)) || fields.has(role(k)) || holdsControl(k),
    );

  const items: Item[] = [];
  const walk = (n: AxNode, depth: number, parent: string, block = "") => {
    const r = role(n);
    const inner = (d: number) => {
      const b = blocks.has(r) ? n.nodeId : block;
      for (const k of kids(n)) walk(k, d, n.nodeId, b);
    };
    if (n.ignored || r === "InlineTextBox") return inner(depth);
    const label = name(n);
    if (r === "StaticText") {
      const text = str(n.name?.value);
      if (text) items.push({ depth, role: "text", text, parent, block });
    } else if (r === "LabelText") {
      // Its text is the name of the field it labels; a field it wraps
      // (<label><input> Follow</label>) still gets its own line.
      for (const k of kids(n)) {
        if (role(k) !== "StaticText") walk(k, depth, parent, block);
      }
    } else if (r === "heading") {
      items.push({
        depth,
        role: "heading",
        text: `h${str(prop(n, "level")) || "?"}: ${label}`,
      });
    } else if (landmarks.has(r) && (label || r !== "region")) {
      items.push({ depth, role: r, text: label ? `${r}: ${label}` : r });
      inner(depth + 1);
    } else if (controls.has(r)) {
      let text = label || "(unnamed)";
      if (prop(n, "selected") === true) text += "*";
      const checked = prop(n, "checked");
      if (checked !== undefined) {
        text +=
          checked === "true" ? " [x]" : checked === "mixed" ? " [-]" : " [ ]";
      }
      if (prop(n, "disabled") === true) text += " (disabled)";
      items.push({ depth, role: r, text });
    } else if (fields.has(r)) {
      const value = str(n.value?.value);
      items.push({
        depth,
        role: r,
        text: `${r}: ${label || "(unnamed)"}${value ? ` = ${JSON.stringify(clip(value, 60))}` : ""}`,
      });
      // A listbox's options are what it offers (and which is chosen).
      if (r === "listbox") inner(depth + 1);
    } else if (tables.has(r)) {
      items.push({ depth, role: r, text: table(n, label) });
    } else if (prose.has(r) && holdsControl(n)) {
      // Its text as its own runs, so the controls keep their role and state.
      for (const k of kids(n)) walk(k, depth, n.nodeId, n.nodeId);
    } else if (prose.has(r)) {
      const text = textOf(n);
      if (text)
        items.push({
          depth,
          role: r,
          text: `${r === "paragraph" ? "text" : r}: ${clip(text, 160)}`,
        });
    } else {
      inner(depth);
    }
  };

  /** "table Name: [A | B] 3 rows": its header row and how many rows follow. */
  const table = (n: AxNode, label: string) => {
    const rows: AxNode[] = [];
    const visit = (x: AxNode) => {
      for (const k of kids(x)) {
        if (role(k) === "row") rows.push(k);
        else if (!tables.has(role(k))) visit(k);
      }
    };
    visit(n);
    const headers = (row: AxNode) => {
      const out: string[] = [];
      const visitCells = (x: AxNode) => {
        for (const k of kids(x)) {
          if (role(k) === "columnheader") out.push(name(k) || "·");
          else if (!tables.has(role(k))) visitCells(k);
        }
      };
      visitCells(row);
      return out;
    };
    const head = rows.map(headers).find((h) => h.length > 0) ?? [];
    const body = rows.filter((row) => headers(row).length === 0).length;
    const cols = head.length ? ` [${head.join(" | ")}]` : "";
    return `${role(n)}${label ? ` ${label}` : ""}:${cols} ${body} row${body === 1 ? "" : "s"}`;
  };

  const all = nodes.filter((n) => !n.ignored);
  const main = all.find((n) => role(n) === "main");
  const root = nodes[0];
  if (main) walk(main, 0, "");
  else if (root) {
    items.push({
      depth: 0,
      role: "note",
      text: "(no main landmark: the whole page)",
    });
    walk(root, 0, "");
  }
  // Dialogs and alerts outside main (portals): what the page is saying now.
  if (main) {
    const inMain = new Set<string>();
    const mark = (n: AxNode) => {
      inMain.add(n.nodeId);
      for (const k of kids(n)) mark(k);
    };
    mark(main);
    for (const n of all) {
      const r = role(n);
      if (
        !inMain.has(n.nodeId) &&
        ["dialog", "alertdialog", "alert"].includes(r)
      ) {
        mark(n);
        walk(n, 0, "");
      }
    }
  }
  return cap(merge(items), max);
}

/** Text pieces as rendered: one element's side by side, others apart. */
function joinText(pieces: { text: string; parent?: string }[]) {
  return pieces
    .map((t, k) =>
      k > 0 && t.parent !== pieces[k - 1]?.parent ? ` ${t.text}` : t.text,
    )
    .join("")
    .replace(/\s+/g, " ")
    .trim();
}

/** Joins runs of the same control (`links: A | B`) and of text into one line each. */
function merge(items: Item[]): { depth: number; text: string }[] {
  const out: { depth: number; text: string }[] = [];
  for (let i = 0; i < items.length; ) {
    const first = items[i] as Item;
    let j = i + 1;
    while (
      j < items.length &&
      items[j]?.role === first.role &&
      items[j]?.depth === first.depth &&
      (controls.has(first.role) ||
        (first.role === "text" && items[j]?.block === first.block))
    ) {
      j++;
    }
    const run = items.slice(i, j);
    if (first.role === "text") {
      const text = joinText(run);
      if (text)
        out.push({ depth: first.depth, text: `text: ${clip(text, 160)}` });
    } else if (run.length > 1) {
      const names = run.map((t) => t.text);
      // checkboxes, switches; links, buttons.
      const plural = first.role.replace(/(x|ch)$/, "$1e");
      let line = `${plural}s: ${clip(names[0] ?? "", 80)}`;
      let k = 1;
      // Room for the separator and a " +N more" after it.
      for (
        ;
        k < names.length &&
        line.length + 3 + (names[k]?.length ?? 0) + 10 <= 180;
        k++
      ) {
        line += ` | ${names[k]}`;
      }
      if (k < names.length) line += ` +${names.length - k} more`;
      out.push({ depth: first.depth, text: line });
    } else {
      const text = controls.has(first.role)
        ? `${first.role}: ${first.text}`
        : first.text;
      out.push({ depth: first.depth, text });
    }
    i = j;
  }
  return out;
}

/**
 * Indents the lines and keeps at most max, saying how many it left out;
 * each line at most 180 characters (a heading or name can run long).
 */
function cap(lines: { depth: number; text: string }[], max: number) {
  const text = lines.map((l) => `${"  ".repeat(l.depth)}${clip(l.text, 180)}`);
  if (text.length <= max) return text;
  return [...text.slice(0, max - 1), `… ${text.length - max + 1} more lines`];
}

/** Where an a11y finding is: these, when named, around it. */
const contexts = new Set([...landmarks, "form", "group"]);
/**
 * s's words, lowercase: its runs of letters, marks and digits, composed
 * first so "é" typed as e + accent is the same word as "é".
 */
const words = (s: string) =>
  s
    .normalize("NFC")
    .toLowerCase()
    .match(/[\p{L}\p{M}\p{N}]+/gu) ?? [];

/**
 * Whether name holds what a control shows as whole words, spacing
 * aside: inline <kbd>s join (shows "Ctrl K", named "Search CtrlK"), but
 * "Logs" isn't in "Catalogs".
 */
function holds(name: string, shown: string) {
  const want = words(shown).join("");
  const have = words(name);
  return have.some((_, i) => {
    let run = "";
    for (const w of have.slice(i)) {
      run += w;
      if (run === want) return true;
      if (run.length >= want.length) return false;
    }
    return false;
  });
}

/**
 * The accessibility problems in a page's tree, one event per rule and
 * role (the first example and how many more): controls, fields and
 * images with no name, and controls whose name leaves out the words
 * they show (speech users say what they see). Text of a single
 * character (an icon's glyph, ×) is not compared. nodes is
 * getFullAXTree's list, root first.
 */
export function a11y(nodes: AxNode[]): PageEvent[] {
  const byId = new Map(nodes.map((n) => [n.nodeId, n]));
  const kids = (n: AxNode) =>
    (n.childIds ?? []).flatMap((id) => byId.get(id) ?? []);
  const role = (n: AxNode) => str(n.role?.value);
  const name = (n: AxNode) => str(n.name?.value).replace(/\s+/g, " ").trim();
  // Through ignored wrappers (a span is "none"); hidden text is ignored itself.
  const shows = (n: AxNode): string =>
    kids(n)
      .map((k) =>
        role(k) === "StaticText"
          ? k.ignored
            ? ""
            : str(k.name?.value)
          : shows(k),
      )
      .join(" ")
      .replace(/\s+/g, " ")
      .trim();

  const found = new Map<string, Extract<PageEvent, { kind: "a11y" }>>();
  const note = (e: Extract<PageEvent, { kind: "a11y" }>) => {
    const had = found.get(`${e.rule} ${e.role}`);
    if (had) had.more++;
    else found.set(`${e.rule} ${e.role}`, e);
  };
  const visit = (n: AxNode, within: string) => {
    if (!n.ignored) {
      const r = role(n);
      const label = name(n);
      const named = controls.has(r) || fields.has(r) || r === "image";
      if (named && !label) {
        note({
          kind: "a11y",
          rule: "unnamed",
          role: r,
          name: "",
          shows: "",
          within,
          more: 0,
        });
      } else if (controls.has(r)) {
        const text = shows(n);
        // One character is an avatar's initial or an icon, not a label:
        // the Account button shows "A" and is rightly named Account.
        if (words(text).join("").length > 1 && !holds(label, text)) {
          note({
            kind: "a11y",
            rule: "mismatch",
            role: r,
            name: label,
            shows: text,
            within,
            more: 0,
          });
        }
      }
      if (label && contexts.has(r)) within = label;
    }
    for (const k of kids(n)) visit(k, within);
  };
  if (nodes[0]) visit(nodes[0], "");
  return [...found.values()];
}
