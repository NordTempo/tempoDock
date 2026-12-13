/*
 * The docs search: the index the site builds (pages/docs/search.json.ts)
 * and the ranking the search palette runs on it (DocsSearch.astro).
 */

/** A docs page in the index. */
export interface IndexPage {
  href: string;
  title: string;
  /** Its section in the docs, such as "Deploy". */
  group: string;
}

/** One searchable part of a page: its intro, or a second or third level section. */
export interface IndexSection {
  /** The page's place in `pages`. */
  page: number;
  /** The section's heading; the page's title for its intro. */
  heading: string;
  /** The heading's id on the page; empty for the intro. */
  anchor: string;
  text: string;
}

/** The search index: /docs/search.json. */
export interface SearchIndex {
  pages: IndexPage[];
  sections: IndexSection[];
}

/** A section's text before it is indexed: its heading (none for the intro) and its Markdown. */
export interface MarkdownSection {
  heading: string | undefined;
  markdown: string;
}

const fence = /^\s*(`{3,}|~{3,})/;

/** Whether a line closes a code block opened with `open`: the same mark, at least as long, alone. */
const closes = (line: string, open: string) => {
  const mark = line.trim();
  return (
    mark.length >= open.length && mark === (open[0] ?? "").repeat(mark.length)
  );
};

/**
 * Splits a page's Markdown at its second and third level headings (not
 * those in code blocks). The first part is the intro, under the title.
 */
export function splitSections(markdown: string): MarkdownSection[] {
  const parts: MarkdownSection[] = [{ heading: undefined, markdown: "" }];
  let open: string | undefined;
  for (const line of markdown.split("\n")) {
    const marker = fence.exec(line)?.[1];
    const inCode = Boolean(open || marker);
    if (marker && !open) open = marker;
    else if (marker && open && closes(line, open)) open = undefined;
    const heading = inCode ? undefined : /^#{2,3} (.+)$/.exec(line);
    if (heading?.[1]) parts.push({ heading: plain(heading[1]), markdown: "" });
    else if (inCode || !/^# /.test(line)) {
      const part = parts.at(-1);
      if (part) part.markdown += `${line}\n`;
    }
  }
  return parts;
}

/** Markdown as words: no link targets, code marks, emphasis or table rules. */
export function plain(markdown: string): string {
  return markdown
    .replace(/^\s*(`{3,}|~{3,}).*$/gm, " ")
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/<[^>]+>/g, " ")
    .replace(/\\\||[`*_|>]|^#+ /gm, (mark) => (mark === "\\|" ? "|" : " "))
    .replace(/-{3,}/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

/** Words that mean the same in a search: a query word also finds these. */
const synonymWords: Record<string, string[]> = {
  update: ["upgrade"],
  upgrade: ["update"],
  env: ["environment", "variable"],
  var: ["variable"],
  cli: ["command"],
  delete: ["remove"],
  remove: ["delete"],
  db: ["database"],
  ssl: ["tls", "certificate"],
  https: ["tls"],
  cert: ["certificate"],
  ssh: ["shell", "exec"],
  secret: ["variable"],
  restore: ["recover"],
  cron: ["scheduled", "job"],
  login: ["sign"],
};

/** A word's stem, so "upgrading" finds "upgrade". */
const stem = (word: string) =>
  word.length > 4 ? word.replace(/(ing|ed|es|e|s)$/, "") : word;

/** The synonyms by stem, the way query words are looked up. */
const synonyms = new Map(
  Object.entries(synonymWords).map(([word, others]) => [
    stem(word),
    others.map(stem),
  ]),
);

/** The words of a text, stemmed; "self-update" also gives "self" and "update". */
export function words(text: string): string[] {
  const out: string[] = [];
  for (const raw of text
    .toLowerCase()
    .match(/[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?/g) ?? []) {
    out.push(stem(raw));
    if (/[-.]/.test(raw))
      for (const piece of raw.split(/[-.]/)) if (piece) out.push(stem(piece));
  }
  return out;
}

/** A search result: the section, its page, and the words that found it (for highlighting). */
export interface Hit {
  section: IndexSection;
  page: IndexPage;
  score: number;
  matched: string[];
}

interface Doc {
  section: IndexSection;
  heading: Set<string>;
  title: Set<string>;
  counts: Map<string, number>;
  length: number;
  all: Set<string>;
}

/**
 * Prepares an index for searching and returns its search: the best
 * sections for a query, best first. A word in a section's heading counts
 * most, then in its page's title, then in its text, each by how rare the
 * word is in the docs (and, in the text, how short the section is). The
 * last word also matches longer words while it is being typed, and a
 * section with every word beats one with some.
 */
export function searcher(index: SearchIndex) {
  const frequency = new Map<string, number>();
  const docs: Doc[] = index.sections.map((section) => {
    const text = words(section.text);
    const counts = new Map<string, number>();
    for (const w of text) counts.set(w, (counts.get(w) ?? 0) + 1);
    const heading = new Set(words(section.heading));
    const title = new Set(words(index.pages[section.page]?.title ?? ""));
    const all = new Set([...heading, ...title, ...counts.keys()]);
    for (const w of all) frequency.set(w, (frequency.get(w) ?? 0) + 1);
    return { section, heading, title, counts, length: text.length, all };
  });
  const vocabulary = [...frequency.keys()];
  const average =
    docs.reduce((sum, d) => sum + d.length, 0) / (docs.length || 1);

  return (query: string, limit = 10): Hit[] => {
    const asked = [...new Set(words(query))];
    const last = asked.at(-1);
    const typing = !/\s$/.test(query);
    const terms = asked.map((word) => {
      const alternatives: [string, number][] = [[word, 1]];
      for (const other of synonyms.get(word) ?? [])
        alternatives.push([other, 0.6]);
      if (word === last && typing && word.length >= 2)
        for (const v of vocabulary)
          if (v !== word && v.startsWith(word)) alternatives.push([v, 0.5]);
      return alternatives;
    });
    if (terms.length === 0) return [];

    const hits: Hit[] = [];
    for (const doc of docs) {
      let score = 0;
      let found = 0;
      const matched: string[] = [];
      for (const alternatives of terms) {
        let best = 0;
        let bestWord = "";
        for (const [w, weight] of alternatives) {
          if (!doc.all.has(w)) continue;
          const rarity = Math.log(1 + docs.length / (frequency.get(w) ?? 1));
          const n = doc.counts.get(w) ?? 0;
          const inText = n
            ? (n * 2.2) / (n + 1.2 * (0.25 + (0.75 * doc.length) / average))
            : 0;
          const value =
            weight *
            rarity *
            ((doc.heading.has(w) ? 6 : 0) +
              (doc.title.has(w) ? 2.5 : 0) +
              inText);
          if (value > best) [best, bestWord] = [value, w];
        }
        if (best > 0) {
          found++;
          matched.push(bestWord);
        }
        score += best;
      }
      if (found === 0) continue;
      const page = index.pages[doc.section.page];
      if (page)
        hits.push({
          section: doc.section,
          page,
          score: score * (found / terms.length) ** 2,
          matched,
        });
    }
    return hits.sort((a, b) => b.score - a.score).slice(0, limit);
  };
}

/** A piece of highlighted text: the text, and whether it is a matched word. */
export type Piece = [text: string, matched: boolean];

/** The pattern that highlights a hit's matched words (by their stems) in its heading and text. */
export function matchPattern(matched: string[]): RegExp | undefined {
  const stems = matched.filter((w) => w.length > 1);
  if (stems.length === 0) return undefined;
  const escaped = stems.map((s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return new RegExp(`\\b(?:${escaped.join("|")})[a-z]*`, "gi");
}

/** Text split into the pieces a pattern matches and the rest. */
export function highlight(text: string, pattern: RegExp | undefined): Piece[] {
  if (!pattern) return [[text, false]];
  const pieces: Piece[] = [];
  let at = 0;
  for (const m of text.matchAll(pattern)) {
    if (m.index > at) pieces.push([text.slice(at, m.index), false]);
    pieces.push([m[0], true]);
    at = m.index + m[0].length;
  }
  if (at < text.length) pieces.push([text.slice(at), false]);
  return pieces;
}

/** About `length` characters of text around the first match, highlighted. */
export function snippet(
  text: string,
  pattern: RegExp | undefined,
  length = 160,
): Piece[] {
  const first = pattern ? text.search(pattern) : -1;
  const from = first > 50 ? text.indexOf(" ", first - 50) + 1 : 0;
  const more = from + length < text.length;
  return highlight(
    `${from ? "…" : ""}${text.slice(from, from + length)}${more ? "…" : ""}`,
    pattern,
  );
}
