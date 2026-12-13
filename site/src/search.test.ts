import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { plain, type SearchIndex, searcher, splitSections } from "./search.ts";

/** The guide as the site indexes it, with each page's file name as its href. */
function guideIndex(): SearchIndex {
  const dir = new URL("../../docs/guide/", import.meta.url);
  const index: SearchIndex = { pages: [], sections: [] };
  for (const file of readdirSync(dir).filter(
    (f) => f.endsWith(".md") && f !== "README.md",
  )) {
    const markdown = readFileSync(new URL(file, dir), "utf8");
    const title = /^# (.+)$/m.exec(markdown)?.[1] ?? file;
    const page =
      index.pages.push({ href: file.replace(/\.md$/, ""), title, group: "" }) -
      1;
    for (const part of splitSections(markdown))
      index.sections.push({
        page,
        heading: part.heading ?? title,
        anchor: "",
        text: plain(part.markdown),
      });
  }
  return index;
}

const search = searcher(guideIndex());

// What people type, and the page that answers it.
const queries: [query: string, page: string, heading?: string][] = [
  ["update cli", "cli", "Update the CLI"],
  ["self-update", "cli", "Update the CLI"],
  ["install cli", "cli"],
  ["upgrade dock", "upgrading"],
  ["ssh into container", "run"],
  ["env var", "variables"],
  ["add postgres", "databases"],
  ["cron job", "jobs"],
  ["https certificate", "tls"],
  ["rollback", "rollback"],
  ["rollb", "rollback"],
  ["custom domain", "domains"],
  ["uninstall", "install"],
  ["cloudflare tunnel", "network"],
  ["add a server", "servers"],
  ["mcp", "mcp"],
  ["two factor", "two-factor"],
  ["preview environment", "previews"],
  ["slow queries", "database-health"],
  ["redirect", "access"],
  ["remove project", "projects"],
  ["https", "tls"],
];

for (const [query, page, heading] of queries)
  test(`"${query}" finds ${page}${heading ? ` › ${heading}` : ""} first`, () => {
    const [hit] = search(query);
    assert.equal(
      hit?.page.href,
      page,
      `found ${hit?.page.href} › ${hit?.section.heading}`,
    );
    if (heading) assert.equal(hit?.section.heading, heading);
  });

test("a section's matched words are the stems of what was typed", () => {
  const [hit] = search("upgrading");
  assert.ok(hit?.matched.includes("upgrad"));
});

test("nothing typed finds nothing", () => {
  assert.deepEqual(search("   "), []);
});
