// shots.ts --check's judgement: which page events fail a route, and the
// text outline of its main region. Run by `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import {
  type AxNode,
  classify,
  consoleText,
  findings,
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
  const axe = (impact: string | null) =>
    level({
      kind: "axe",
      id: "button-name",
      impact,
      help: "h",
      targets: [".b"],
    });
  assert.equal(axe("critical"), "error");
  assert.equal(axe("serious"), "error");
  assert.equal(axe("moderate"), "none");
  assert.equal(axe(null), "none");
});

test("a finding names the method, path and status, or the first selector", () => {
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
  assert.equal(
    classify(
      {
        kind: "axe",
        id: "button-name",
        impact: "critical",
        help: "Buttons need text",
        targets: [".a", ".b", ".c"],
      },
      origin,
    )?.text,
    "axe critical button-name: .a (+2 more): Buttons need text",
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
    ["3", "main", "", ["4", "5", "6", "7", "8", "9", "10"]],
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
    "  checkbox: Follow [x]",
  ]);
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
