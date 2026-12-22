import { type CollectionEntry, getCollection } from "astro:content";
import { guideHref } from "./guide";
import type { Rail } from "./tones";

/** One guide page: its entry, title (the page's first heading) and address. */
export interface Guide {
  slug: string;
  title: string;
  href: string;
  /** What the page is for, from the README's table. */
  summary: string;
  entry: CollectionEntry<"guide">;
}

/** Something people come to the docs to do, and its pages in reading order. */
export interface Group {
  name: string;
  rail: Rail;
  guides: Guide[];
}

/**
 * The docs' tasks: the guide's README sections each takes over, and single
 * pages it takes from other sections, which come after its sections' own.
 */
const tasks: {
  name: string;
  rail: Rail;
  sections: string[];
  pages?: string[];
}[] = [
  {
    name: "Setting up",
    rail: "quiet",
    sections: ["Start", "Domains"],
    pages: ["templates"],
  },
  { name: "Pushing", rail: "quiet", sections: ["Deploy"] },
  {
    name: "Fixing",
    rail: "errors",
    sections: [],
    pages: ["releases", "rollback", "watching", "restore", "recover"],
  },
  {
    name: "Handing it to an agent",
    rail: "agents",
    sections: ["Automate"],
    pages: ["locks"],
  },
  {
    name: "Watching",
    rail: "analytics",
    sections: ["Watch"],
    pages: ["uptime"],
  },
  { name: "Working with data", rail: "data", sections: ["Data"] },
  { name: "Bringing the team", rail: "status", sections: ["Team"] },
  {
    name: "Running the server",
    rail: "deploys",
    sections: ["Run the platform"],
  },
];

/** A page's title: its first heading. */
const titleOf = (entry: CollectionEntry<"guide">) =>
  /^# (.+)$/m.exec(entry.body ?? "")?.[1] ?? entry.id;

/** Markdown inline marks and links off a README table cell. */
const plain = (cell: string) =>
  cell.replace(/\[([^\]]+)\]\([^)]+\)/g, "$1").replace(/[`*]/g, "");

/**
 * The docs: every page of docs/guide, grouped by task, and all of them in
 * reading order. The guide's README lists the pages in tables under second
 * level headings, its sections. Fails when a page in docs/guide isn't in
 * the README, the README lists one that doesn't exist, or no task has a
 * section.
 */
export async function loadDocs() {
  const entries = await getCollection("guide");
  const byId = new Map(entries.map((entry) => [entry.id, entry]));
  const front = byId.get("readme");
  if (!front) throw new Error("docs/guide has no README.md");

  const listed = new Map<string, Guide & { section: string }>();
  let section = "";
  for (const line of (front.body ?? "").split("\n")) {
    section = /^## (.+)$/.exec(line)?.[1] ?? section;
    const [, slug, cell = ""] =
      /^\| \[[^\]]+\]\(([a-z0-9-]+)\.md\) \| (.+) \|$/.exec(line) ?? [];
    if (!slug) continue;
    const entry = byId.get(slug);
    if (!entry)
      throw new Error(
        `README.md lists ${slug}, but docs/guide has no ${slug}.md`,
      );
    if (!tasks.some((task) => task.sections.includes(section)))
      throw new Error(
        `give the README's section "${section}" to a task in site/src/docs.ts`,
      );
    listed.set(slug, {
      slug,
      title: titleOf(entry),
      href: guideHref(slug),
      summary: plain(cell),
      entry,
      section,
    });
  }
  const unlisted = entries.filter(
    (e) => e.id !== "readme" && !listed.has(e.id),
  );
  if (unlisted.length > 0)
    throw new Error(
      `add ${unlisted.map((e) => e.id).join(", ")} to a section of docs/guide/README.md`,
    );

  const taken = new Set(tasks.flatMap((task) => task.pages ?? []));
  const groups = tasks.map(({ name, rail, sections, pages = [] }): Group => {
    const own = [...listed.values()].filter(
      (guide) => sections.includes(guide.section) && !taken.has(guide.slug),
    );
    const others = pages.map((slug) => {
      const guide = listed.get(slug);
      if (!guide) throw new Error(`site/src/docs.ts: no guide page ${slug}`);
      return guide;
    });
    return { name, rail, guides: [...own, ...others] };
  });
  return { groups, guides: groups.flatMap((group) => group.guides) };
}
