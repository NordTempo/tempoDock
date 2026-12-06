/**
 * Writes docs/feature-map.md: Dock's UI features in the words people use
 * ("the Shell tab", "Builders", "the queue panel") mapped to routes, code
 * and `dock` commands, so an agent asked about one needs no guessing.
 * Everything comes from what the UI already declares: the route tree
 * (routeTree.gen.ts), help's topics, places and topic-per-route
 * (features/help), the console's navigation, the Settings pages'
 * sections and the panels' open functions. `make generate` runs it;
 * `pnpm check` runs it with --check, which fails when the map is stale.
 *
 *   node scripts/featuremap.ts           # from web/
 *   node scripts/featuremap.ts --check
 */
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { consoleNav } from "../src/features/console/nav.ts";
import {
  orgPlaces,
  type Place,
  projectPlaces,
  servicePlaces,
} from "../src/features/help/places.ts";
import { type TopicId, topicIds, topics } from "../src/features/help/topics.ts";
import { topicAt } from "../src/features/help/where.ts";
import { projectSettingSections } from "../src/features/overview/sections.ts";
import { serviceSettingSections } from "../src/features/settings/sections.ts";

const web = resolve(import.meta.dirname, "..");
const src = join(web, "src");
const out = resolve(web, "../docs/feature-map.md");

const read = (path: string) => readFileSync(path, "utf8");
/** Text for a table cell. */
const cell = (s: string) => s.replace(/\|/g, "\\|").replace(/\s+/g, " ").trim();
const code = (s: string) => `\`${s}\``;

/** Where a help "Do" row's link goes, as a route with an optional #section. */
function placeRoute(at: Place): string {
  if ("s" in at) return withHash(servicePlaces[at.s]);
  if ("p" in at) return withHash(projectPlaces[at.p]);
  if ("o" in at) return withHash(orgPlaces[at.o]);
  return "account" in at ? "/account" : "/console";
}
function withHash(p: { to: string; hash?: string }) {
  return p.hash ? `${p.to}#${p.hash}` : p.to;
}

// The routes, from the router's generated tree: id, path and file.
const tree = read(join(src, "routeTree.gen.ts"));
const files = new Map(
  [
    ...tree.matchAll(/import \{ Route as (\w+) \} from '\.\/routes\/(.+)'/g),
  ].map(([, name, file]) => [name, `routes/${file}.tsx`]),
);
type Route = { id: string; path: string; file: string; redirect?: string };
const routes: Route[] = [
  ...tree.matchAll(
    /id: '(.+)'\n\s+path: '.*'\n\s+fullPath: '(.+)'\n\s+preLoaderRoute: typeof (\w+)/g,
  ),
].map(([, id = "", path = "", name = ""]) => ({
  id,
  path: path.length > 1 ? path.replace(/\/$/, "") : path,
  file: files.get(name) ?? "",
  redirect: redirectOf(files.get(name) ?? ""),
}));

/**
 * Where an old address sends people: a route with no component whose
 * beforeLoad throws a redirect, to a route (and #section) or to an href
 * it computes.
 */
function redirectOf(file: string) {
  const text = read(join(src, file));
  const at = text.indexOf("throw redirect({");
  if (at < 0 || /\bcomponent\b/.test(text)) return undefined;
  const call = text.slice(at, text.indexOf("});", at));
  const to = /\bto: "([^"]+)"/.exec(call)?.[1];
  const hash = /\bhash: "([^"]+)"/.exec(call)?.[1];
  if (!to) return `computed in ${file}`;
  return hash ? `${to}#${hash}` : to;
}

/**
 * A route that only says "Not found" (a catch-all whose beforeLoad
 * throws notFound, with no component): not a page.
 */
function notFoundOnly(file: string) {
  const text = read(join(src, file));
  return (
    /beforeLoad: \(\) => \{\s*throw notFound\(\);\s*\}/.test(text) &&
    !/\bcomponent:/.test(text)
  );
}

/** The feature folders a source file imports, statically or lazily. */
const featuresOf = (file: string) =>
  [...read(join(src, file)).matchAll(/["']\.\.\/features\/([\w-]+)\//g)].map(
    ([, f]) => `features/${f}`,
  );

// Names people use for a page: help's places, then the console's tabs.
const names = new Map<string, string>();
for (const places of [servicePlaces, projectPlaces, orgPlaces]) {
  for (const p of Object.values(places)) {
    if (!("hash" in p) && !names.has(p.to)) names.set(p.to, p.label);
  }
}
for (const entry of consoleNav) {
  for (const p of entry.pages) {
    names.set(
      p.to,
      p.label === entry.label ? p.label : `${entry.label} › ${p.label}`,
    );
  }
}
/**
 * A page's name: declared, or its path's last words ("settings ›
 * members"); one under a list is "images › one", a project's or an
 * environment's own page its "overview".
 */
function nameOf(path: string) {
  const known = names.get(path);
  if (known) return known;
  const parts = path.split("/").filter(Boolean);
  const words = parts
    .filter((s) => !s.startsWith("$"))
    .slice(-2)
    .map((s) => s.replace(/-/g, " "));
  const last = parts.at(-1) ?? "";
  if (!last.startsWith("$")) return words.join(" › ") || "home";
  return words.length > 0
    ? `${words.join(" › ")} › one`
    : `${last.slice(1)} overview`;
}

// The do rows' commands, by the route (and #section) they point at.
const cliAt = new Map<string, string[]>();
for (const id of topicIds) {
  for (const row of topics[id].do) {
    if (!row.at || !row.cli) continue;
    const at = placeRoute(row.at);
    const here = cliAt.get(at) ?? [];
    if (!here.includes(row.cli)) cliAt.set(at, [...here, row.cli]);
  }
}

/** Which part of the UI a route belongs to. */
function scopeOf(path: string) {
  if (path.startsWith("/console")) return "console";
  if (path.startsWith("/$org/$project/$environment/$service")) return "service";
  if (path.startsWith("/$org/$project")) return "project";
  if (path.startsWith("/$org")) return "org";
  return path === "/account" ? "account" : "signed out";
}

// One row per page; a layout and its index share a path and a row, whose
// file is the layout's. Old addresses that only redirect get their own list.
const pages = new Map<string, { route: Route; features: Set<string> }>();
const redirects = new Map<string, string>();
for (const route of routes) {
  if (route.id === "/_app" || notFoundOnly(route.file)) continue;
  const row = pages.get(route.path);
  const features = featuresOf(route.file);
  if (row) {
    for (const f of features) row.features.add(f);
    redirects.delete(route.path);
  } else {
    pages.set(route.path, { route, features: new Set(features) });
    if (route.redirect) redirects.set(route.path, route.redirect);
  }
}
for (const path of redirects.keys()) pages.delete(path);

const lines: string[] = [
  "# Feature map",
  "",
  "<!-- Generated by web/scripts/featuremap.ts (make generate); pnpm check fails when it is stale. Don't edit by hand. -->",
  "",
  "Dock's UI features in the words people use, with their routes, code and",
  "`dock` commands. Routes are the router's paths: `$org`, `$project`,",
  "`$environment` and `$service` are parameters, and",
  "`node web/scripts/shots.ts --check '<route>'` checks one (text:",
  "findings and an outline; without --check, screenshots;",
  "`.claude/skills/ui-shots`). Code is under `web/src/`: the route's file,",
  "then the feature folders it uses. --check fills in the seed's",
  "`$org`, `$project`, `$environment` and `$service`; give any other",
  "parameter a real value, as in",
  "`--check '/$org/$project/$environment/$service/history/3'`.",
  "",
  "## Pages",
  "",
  "| Page | Route | Where | Help topic | Code | CLI |",
  "| --- | --- | --- | --- | --- | --- |",
];
for (const [path, { route, features }] of [...pages].sort(([a], [b]) =>
  a.localeCompare(b),
)) {
  const topic =
    path.startsWith("/$org") ||
    path.startsWith("/console") ||
    path === "/account"
      ? topics[topicAt(route.id)].title
      : "";
  lines.push(
    `| ${cell(nameOf(path))} | ${code(path)} | ${scopeOf(path)} | ${topic} | ${[route.file, ...[...features].sort()].join(", ")} | ${(cliAt.get(path) ?? []).map(code).join(", ")} |`,
  );
}

lines.push(
  "",
  "## Old addresses",
  "",
  "Routes that only redirect, so old links keep working.",
  "",
  "| Route | Goes to |",
  "| --- | --- |",
  ...[...redirects]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([from, to]) => `| ${code(from)} | ${code(to)} |`),
);

lines.push(
  "",
  "## Settings sections",
  "",
  "Sections of the Settings pages, by anchor; the palette finds them by these words.",
  "",
  "| Section | Route | Words | CLI |",
  "| --- | --- | --- | --- |",
);
const sections = [
  ...serviceSettingSections.map((s) => ({
    ...s,
    route: `/$org/$project/$environment/$service/settings#${s.id}`,
  })),
  ...projectSettingSections.map((s) => ({
    ...s,
    route:
      s.scope === "environment"
        ? `/$org/$project/settings#${s.id}`
        : `/$org/$project/project-settings#${s.id}`,
  })),
];
for (const s of sections) {
  lines.push(
    `| ${cell(s.label)} | ${code(s.route)} | ${cell(s.words.join(", "))} | ${(cliAt.get(s.route) ?? []).map(code).join(", ")} |`,
  );
}

// Panels and dialogs: no route, opened by a function in a feature.
lines.push(
  "",
  "## Panels and dialogs",
  "",
  "No route of their own: an `open*` function shows them over the page.",
  "",
  "| Opens | Function | Opened from |",
  "| --- | --- | --- |",
);
const sources = (dir: string): string[] =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory()
      ? sources(join(dir, e.name))
      : /\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name)
        ? [join(dir, e.name)]
        : [],
  );
const all = sources(src).map((f) => ({
  file: relative(src, f),
  text: read(f),
}));
for (const { file, text } of all) {
  for (const [, doc = "", fn = ""] of text.matchAll(
    /\/\*\*((?:[^*]|\*(?!\/))*)\*\/\s*export const (open[A-Z]\w*)/g,
  )) {
    const what = doc
      .trim()
      .replace(/^\s*\*\s?/gm, "")
      .replace(/\s*\(ADRs? \d+\)/g, "")
      .split(/(?<=\.)\s/)[0];
    const callers = all
      .filter((f) => f.file !== file && new RegExp(`\\b${fn}\\(`).test(f.text))
      .map((f) => f.file)
      .sort();
    lines.push(
      `| ${cell(what ?? "")} | ${code(fn)} in ${file} | ${callers.join(", ")} |`,
    );
  }
}

lines.push(
  "",
  "## Help topics",
  "",
  "The in-app help's topics (`features/help/topics.ts`), each with its guide page and commands.",
  "",
  "| Topic | What | Search words | Guide | CLI |",
  "| --- | --- | --- | --- | --- |",
);
for (const id of topicIds satisfies readonly TopicId[]) {
  const t = topics[id];
  const [page, anchor] = t.guide.split("#");
  const cli = [...new Set(t.do.flatMap((d) => (d.cli ? [d.cli] : [])))];
  lines.push(
    `| ${cell(t.title)} (${id}) | ${cell(t.what)} | ${cell(t.words ?? "")} | docs/guide/${page}.md${anchor ? `#${anchor}` : ""} | ${cli.map(code).join(", ")} |`,
  );
}

const map = `${lines.join("\n")}\n`;
if (process.argv.includes("--check")) {
  let current = "";
  try {
    current = read(out);
  } catch {
    // missing: stale
  }
  if (current !== map) {
    console.error(
      "docs/feature-map.md is stale: run `pnpm gen:featuremap` in web/ (or make generate) and commit it.",
    );
    process.exit(1);
  }
} else {
  writeFileSync(out, map);
}
