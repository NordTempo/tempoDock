// shots.ts --check's judgement: which page events fail a route, and the
// text outline of its main region. Run by `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import {
  type AxNode,
  a11y,
  classify,
  consoleText,
  findings,
  matching,
  outline,
} from "./check.ts";

const origin = "http://127.0.0.1:5173";

test("errors fail a route, 4xx only warns, noise is dropped", () => {
  const level = (e: Parameters<typeof classify>[0]) =>
    classify(e, origin)?.level ?? "none";
  const res = (status: number) =>
    ({
      kind: "response",
      method: "GET",
      url: `${origin}/api/v1/x`,
      status,
    }) as const;
  assert.equal(level(res(200)), "none");
  assert.equal(level(res(404)), "warn");
  assert.equal(level(res(503)), "error");
  assert.equal(
    level({ kind: "console", level: "error", text: "boom" }),
    "error",
  );
  assert.equal(
    level({ kind: "console", level: "warning", text: "meh" }),
    "none",
  );
  assert.equal(level({ kind: "exception", text: "TypeError: x" }), "error");
  const failed = (error: string, canceled: boolean) =>
    level({
      kind: "failed",
      method: "GET",
      url: `${origin}/a`,
      error,
      canceled,
    });
  assert.equal(failed("net::ERR_CONNECTION_REFUSED", false), "error");
  assert.equal(failed("net::ERR_ABORTED", false), "none");
  assert.equal(failed("net::ERR_FAILED", true), "none");
  assert.equal(level({ kind: "pending", what: "quiet" }), "error");
  assert.equal(
    level({ kind: "misfit", at: 390, what: "the page is 9px too wide" }),
    "error",
  );
  assert.equal(
    classify(
      { kind: "misfit", at: 1440, deploys: true, what: "a table is too wide" },
      origin,
    )?.text,
    "layout at 1440px with Deploys open: a table is too wide",
  );
  assert.equal(
    classify(
      { kind: "pending", method: "GET", url: `${origin}/api/v1/slow` },
      origin,
    )?.text,
    "still loading: GET /api/v1/slow after 15s",
  );
});

test("a finding names the method, path and status", () => {
  assert.equal(
    classify(
      {
        kind: "response",
        method: "POST",
        url: `${origin}/api/v1/x?a=1`,
        status: 500,
      },
      origin,
    )?.text,
    "POST /api/v1/x?a=1 500",
  );
  const twice = { kind: "exception", text: "Error: x\n    at f" } as const;
  assert.deepEqual(
    findings([twice, twice], origin).map((f) => f.text),
    ["exception: Error: x"],
  );
});

test("console text fills a format string as DevTools does", () => {
  assert.equal(
    consoleText([
      { value: "%o failed: %s%c" },
      { description: "ApiError: off" },
      { value: "twice" },
      { value: "color: red" },
      { value: 3 },
    ]),
    "ApiError: off failed: twice 3",
  );
});

/** A tree from [id, role, name, children, props?] rows; the first is the root. */
function tree(
  rows: [string, string, string, string[], Record<string, unknown>?][],
): AxNode[] {
  return rows.map(([nodeId, role, name, childIds, props]) => ({
    nodeId,
    role: { value: role },
    name: { value: name },
    childIds,
    properties: Object.entries(props ?? {}).map(([n, v]) => ({
      name: n,
      value: { value: v },
    })),
  }));
}

test("outline keeps main's landmarks, headings, controls, fields and tables", () => {
  const nodes = tree([
    ["1", "RootWebArea", "", ["2", "3"]],
    ["2", "navigation", "Sidebar", ["2a"]],
    ["2a", "link", "Elsewhere", []],
    ["3", "main", "", ["4", "5", "6", "7", "8", "9", "10", "11", "12"]],
    ["4", "heading", "web", [], { level: 1 }],
    ["5", "generic", "", ["5a", "5b", "5c"]],
    ["5a", "StaticText", "running", []],
    ["5b", "StaticText", " · r", []],
    ["5c", "StaticText", "6", []],
    ["6", "navigation", "Service", ["6a", "6b"]],
    ["6a", "link", "Overview", [], { selected: true }],
    ["6b", "link", "Logs", []],
    ["7", "button", "Deploy", []],
    ["8", "textbox", "Filter", []],
    ["9", "table", "", ["9h", "9r1", "9r2"]],
    ["9h", "row", "", ["9c1", "9c2"]],
    ["9c1", "columnheader", "Release", []],
    ["9c2", "columnheader", "Status", []],
    ["9r1", "row", "", []],
    ["9r2", "row", "", []],
    ["10", "checkbox", "Follow", [], { checked: "true" }],
    ["11", "checkbox", "Some", [], { checked: "mixed" }],
    ["12", "checkbox", "None", [], { checked: "false" }],
  ]);
  assert.deepEqual(outline(nodes), [
    "main",
    "  h1: web",
    "  text: running · r6",
    "  navigation: Service",
    "    links: Overview* | Logs",
    "  button: Deploy",
    "  textbox: Filter",
    "  table: [Release | Status] 2 rows",
    "  checkboxes: Follow [x] | Some [-] | None [ ]",
  ]);
});

test("a label wrapping a checkbox keeps the checkbox", () => {
  const nodes = tree([
    ["1", "main", "", ["2"]],
    ["2", "LabelText", "", ["2a", "2b"]],
    ["2a", "checkbox", "Follow", [], { checked: "true" }],
    ["2b", "StaticText", "Follow", []],
  ]);
  assert.deepEqual(outline(nodes), ["main", "  checkbox: Follow [x]"]);
});

test("a paragraph holding a control keeps the control's role and state", () => {
  const nodes = tree([
    ["1", "main", "", ["2", "3"]],
    ["2", "paragraph", "", ["2a"]],
    ["2a", "StaticText", "Plain words", []],
    ["3", "paragraph", "", ["3a", "3b"]],
    ["3a", "StaticText", "From template shop.", []],
    ["3b", "button", "Remove template", [], { disabled: true }],
  ]);
  assert.deepEqual(outline(nodes), [
    "main",
    "  text: Plain words",
    "  text: From template shop.",
    "  button: Remove template (disabled)",
  ]);
});

test("outline says when there is no main, and caps its length", () => {
  const items = Array.from({ length: 80 }, (_, i) => `h${i}`);
  const nodes = tree([
    ["1", "RootWebArea", "", items],
    ...items.map(
      (id): [string, string, string, string[], Record<string, unknown>] => [
        id,
        "heading",
        id,
        [],
        { level: 2 },
      ],
    ),
  ]);
  const lines = outline(nodes, 10);
  assert.equal(lines.length, 10);
  assert.equal(lines[0], "(no main landmark: the whole page)");
  assert.equal(lines[9], "… 72 more lines");
});

test("a11y flags unnamed controls and names that leave out what shows", () => {
  const nodes = tree([
    ["1", "RootWebArea", "", ["2"]],
    ["2", "main", "", ["3", "4", "5", "6", "7", "8", "9"]],
    ["3", "form", "Source", ["3a", "3b"]],
    ["3a", "button", "", []],
    ["3b", "button", "", []],
    // Its text under an ignored wrapper, as a span in a button is.
    ["4", "button", "Groups of ada", ["4a"]],
    ["4a", "none", "", ["4b"]],
    ["4b", "StaticText", "Admins", []],
    // Spacing differs (inline <kbd>s), the words don't.
    ["5", "button", "Search CtrlK", ["5a", "5b"]],
    ["5a", "StaticText", "Ctrl", []],
    ["5b", "StaticText", "K", []],
    // A word inside another word isn't the word.
    ["8", "link", "Catalogs", ["8a"]],
    ["8a", "StaticText", "Logs", []],
    // An icon's glyph is not compared.
    ["6", "button", "Close", ["6a"]],
    ["6a", "StaticText", "×", []],
    ["7", "link", "Logs", ["7a"]],
    ["7a", "StaticText", "Logs", []],
    // The same word, its accent composed in one and combined in the other.
    ["9", "button", "Café settings", ["9a"]],
    ["9a", "StaticText", "Cafe\u0301", []],
  ]);
  const texts = a11y(
    nodes.map((n) => (n.nodeId === "4a" ? { ...n, ignored: true } : n)),
  ).map((e) => classify(e, origin)?.text);
  assert.deepEqual(texts, [
    'a11y: button with no name in "Source" (+1 more)',
    'a11y: button "Groups of ada" shows "Admins": its name should contain what it shows',
    'a11y: link "Catalogs" shows "Logs": its name should contain what it shows',
  ]);
});

test("a listbox shows its options and the chosen one", () => {
  const nodes = tree([
    ["1", "RootWebArea", "", ["2"]],
    ["2", "main", "", ["3"]],
    ["3", "listbox", "Templates", ["3a", "3b"]],
    ["3a", "option", "Postgres", [], { selected: true }],
    ["3b", "option", "Redis", []],
  ]);
  assert.deepEqual(outline(nodes), [
    "main",
    "  listbox: Templates",
    "    options: Postgres* | Redis",
  ]);
});

test("a target is the enabled control of that role and name, in what is named around it", () => {
  const node = (
    id: number,
    role: string,
    name: string,
    parent?: number,
    disabled = false,
  ): AxNode => ({
    nodeId: String(id),
    backendDOMNodeId: id,
    role: { value: role },
    name: { value: name },
    ...(parent && { parentId: String(parent) }),
    ...(disabled && {
      properties: [{ name: "disabled", value: { value: true } }],
    }),
  });
  const nodes = [
    node(1, "main", ""),
    node(2, "button", "Create token N", 1),
    node(3, "dialog", "Create token", 1),
    node(4, "generic", "", 3),
    node(5, "button", "Create token", 4),
    node(6, "button", "Save", 1, true),
    node(7, "heading", "Create token", 3),
  ];
  const role = "button";
  assert.deepEqual(matching(nodes, { role, name: "Create token" }), [5]);
  assert.deepEqual(matching(nodes, { role, name: /^Create token/ }), [2, 5]);
  assert.deepEqual(
    matching(nodes, { role, name: /^Create/, in: "Create token" }),
    [5],
  );
  assert.deepEqual(matching(nodes, { role, name: "Save" }), []);
});
