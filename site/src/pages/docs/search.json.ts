import { render } from "astro:content";
import type { APIRoute } from "astro";
import { loadDocs } from "../../docs";
import { plain, type SearchIndex, splitSections } from "../../search";

/**
 * The search index: every page's intro and second and third level
 * sections, as text, with the heading ids the rendered page has. Built
 * with the site; the search palette (DocsSearch) fetches it when opened.
 */
export const GET: APIRoute = async () => {
  const { groups } = await loadDocs();
  const index: SearchIndex = { pages: [], sections: [] };
  for (const group of groups) {
    for (const guide of group.guides) {
      const page =
        index.pages.push({
          href: guide.href,
          title: guide.title,
          group: group.name,
        }) - 1;
      const [intro, ...parts] = splitSections(guide.entry.body ?? "");
      const ids = (await render(guide.entry)).headings.filter(
        (h) => h.depth === 2 || h.depth === 3,
      );
      if (ids.length !== parts.length)
        throw new Error(
          `${guide.slug}: ${ids.length} headings rendered, ${parts.length} found`,
        );
      index.sections.push(
        {
          page,
          heading: guide.title,
          anchor: "",
          text: plain(intro?.markdown ?? ""),
        },
        ...parts.map((part, n) => ({
          page,
          heading: part.heading ?? "",
          anchor: ids[n]?.slug ?? "",
          text: plain(part.markdown),
        })),
      );
    }
  }
  return Response.json(index);
};
