import { type CollectionEntry, getCollection } from "astro:content";
import { guideHref } from "./guide";

/** One guide page: its entry, title (the page's first heading) and address. */
export interface Guide {
  slug: string;
  title: string;
  href: string;
  /** What the page is for, from the README's table. */
  summary: string;
  entry: CollectionEntry<"guide">;
}

/** A section of the docs, such as "Deploy", and its pages in reading order. */
export interface Group {
  name: string;
  guides: Guide[];
}

/** A page's title: its first heading. */
const titleOf = (entry: CollectionEntry<"guide">) =>
  /^# (.+)$/m.exec(entry.body ?? "")?.[1] ?? entry.id;

/** Markdown inline marks and links off a README table cell. */
const plain = (cell: string) =>
  cell.replace(/\[([^\]]+)\]\([^)]+\)/g, "$1").replace(/[`*]/g, "");

/**
 * The docs: the front page (README.md) and the pages in their sections,
 * in reading order. The README's second level headings are the sections
 * and its tables their pages. Fails when a page in docs/guide isn't in
 * the README, or the README lists one that doesn't exist.
 */
export async function loadDocs() {
  const entries = await getCollection("guide");
  const byId = new Map(entries.map((entry) => [entry.id, entry]));
  const front = byId.get("readme");
  if (!front) throw new Error("docs/guide has no README.md");

  const groups: Group[] = [];
  for (const line of (front.body ?? "").split("\n")) {
    const section = /^## (.+)$/.exec(line)?.[1];
    if (section) groups.push({ name: section, guides: [] });
    const row = /^\| \[[^\]]+\]\(([a-z0-9-]+)\.md\) \| (.+) \|$/.exec(line);
    if (!row?.[1]) continue;
    const [, slug, cell] = row;
    const entry = byId.get(slug);
    if (!entry)
      throw new Error(
        `README.md lists ${slug}, but docs/guide has no ${slug}.md`,
      );
    const group = groups.at(-1);
    if (!group) throw new Error(`README.md lists ${slug} before any section`);
    group.guides.push({
      slug,
      title: titleOf(entry),
      href: guideHref(slug),
      summary: plain(cell ?? ""),
      entry,
    });
  }
  const guides = groups.flatMap((group) => group.guides);

  const listed = new Set<string>(guides.map((g) => g.slug));
  const unlisted = entries.filter(
    (e) => e.id !== "readme" && !listed.has(e.id),
  );
  if (unlisted.length > 0)
    throw new Error(
      `add ${unlisted.map((e) => e.id).join(", ")} to a section of docs/guide/README.md`,
    );

  return { front, groups, guides };
}
