// A replay's images and fonts through Dock (ADR 0124). The console's
// Content-Security-Policy keeps the replay's frame from loading anything
// from the recorded site's hosts, so the player points every image and
// font address on one of the site's hostnames at the site's asset
// endpoint, which fetches it from the daemon. rrweb records addresses
// absolute, so only absolute ones are rewritten; other hosts' stay as
// they are, and stay blocked.

/** A serialized DOM node, as far as the rewriter reads it. */
type Node = {
  id?: number;
  type?: number;
  tagName?: string;
  attributes?: Record<string, unknown>;
  textContent?: string;
  childNodes?: Node[];
};

type Incremental = {
  source?: number;
  adds?: { parentId?: number; node?: Node; rule?: string }[];
  attributes?: { id?: number; attributes?: Record<string, unknown> }[];
  texts?: { id?: number; value?: string | null }[];
  replace?: string;
  replaceSync?: string;
  set?: { value?: string };
  styles?: { rules?: { rule?: string }[] }[];
};

const fullSnapshot = 2;
const incremental = 3;
const mutation = 0;
const styleSheetRule = 8;
const styleDeclaration = 13;
const adoptedStyleSheet = 15;

/**
 * A rewriter of a recording's events, in place, for the site whose asset
 * endpoint is `endpoint` (already carrying its org) and whose hostnames
 * are `hosts`. It returns the events it was given.
 */
export function assetRewriter(endpoint: string, hosts: string[]) {
  const on = new Set(hosts.map((h) => h.toLowerCase()));
  const sep = endpoint.includes("?") ? "&" : "?";
  const url = (raw: string) => {
    if (!/^https?:\/\//i.test(raw)) return raw;
    try {
      const u = new URL(raw);
      const dot = u.host.indexOf(".");
      if (!on.has(u.host) && (dot < 0 || !on.has(`*${u.host.slice(dot)}`)))
        return raw;
      const hash = u.hash;
      u.hash = "";
      const q = encodeURIComponent(u.href).replace(
        /['()]/g,
        (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`,
      );
      return `${endpoint}${sep}url=${q}${hash}`;
    } catch {
      return raw;
    }
  };
  const space = (c: string) =>
    c === " " || c === "\t" || c === "\n" || c === "\r" || c === "\f";
  const srcset = (text: string) => {
    let out = "";
    let i = 0;
    while (i < text.length) {
      let a = i;
      while (
        a < text.length &&
        (text.charAt(a) === "," || space(text.charAt(a)))
      )
        a++;
      let j = a;
      while (j < text.length && !space(text.charAt(j))) j++;
      let end = j;
      while (end > a && text.charAt(end - 1) === ",") end--;
      out += text.slice(i, a) + url(text.slice(a, end)) + text.slice(end, j);
      i = j;
      if (end < j) continue;
      while (j < text.length && text.charAt(j) !== ",") j++;
      out += text.slice(i, j);
      i = j;
    }
    return out;
  };
  const stringEnd = (text: string, at: number) => {
    const quote = text.charAt(at);
    let j = at + 1;
    while (j < text.length) {
      const c = text.charAt(j);
      if (c === "\\") j += 2;
      else if (c === quote) return j + 1;
      else if (c === "\n") return j;
      else j++;
    }
    return text.length;
  };
  const ident = (c: string) => /[\w-]/.test(c);
  const css = (text: string) => {
    let out = "";
    let from = 0;
    let i = 0;
    while (i < text.length) {
      const c = text.charAt(i);
      if (c === "/" && text.charAt(i + 1) === "*") {
        const close = text.indexOf("*/", i + 2);
        i = close < 0 ? text.length : close + 2;
        continue;
      }
      if (c === '"' || c === "'") {
        i = stringEnd(text, i);
        continue;
      }
      if (
        (c !== "u" && c !== "U") ||
        text.slice(i, i + 4).toLowerCase() !== "url(" ||
        ident(text.charAt(i - 1))
      ) {
        i++;
        continue;
      }
      let start = i + 4;
      while (start < text.length && space(text.charAt(start))) start++;
      const quote = text.charAt(start);
      let end: number;
      if (quote === '"' || quote === "'") {
        i = stringEnd(text, start);
        start++;
        end = i - 1;
        if (end < start || text.charAt(end) !== quote) continue;
        let k = i;
        while (k < text.length && space(text.charAt(k))) k++;
        if (text.charAt(k) !== ")") continue;
      } else {
        const close = text.indexOf(")", start);
        i = close < 0 ? text.length : close;
        end = i;
        while (end > start && space(text.charAt(end - 1))) end--;
      }
      const raw = text.slice(start, end);
      if (raw.includes("\\")) continue;
      out += text.slice(from, start) + url(raw);
      from = end;
    }
    return out + text.slice(from);
  };
  const attr = (name: string, value: unknown, tag?: string): unknown => {
    if (typeof value !== "string") {
      if (name === "style" && value && typeof value === "object") {
        for (const [k, v] of Object.entries(value)) {
          if (typeof v === "string")
            (value as Record<string, unknown>)[k] = css(v);
          else if (Array.isArray(v) && typeof v[0] === "string")
            v[0] = css(v[0]);
        }
      }
      return value;
    }
    switch (name) {
      case "src":
      case "poster":
        return url(value);
      case "srcset":
        return srcset(value);
      case "style":
      case "_cssText":
        return css(value);
      case "href":
      case "xlink:href":
        return tag === "image" ? url(value) : value;
    }
    return value;
  };
  const attrs = (a: Record<string, unknown> | undefined, tag?: string) => {
    if (!a) return;
    for (const [k, v] of Object.entries(a)) a[k] = attr(k, v, tag);
  };
  const images = new Set<number>();
  const styleElements = new Set<number>();
  const styleTexts = new Set<number>();
  const walk = (node: Node | undefined, inStyle: boolean) => {
    if (!node) return;
    const tag = node.type === 2 ? node.tagName?.toLowerCase() : undefined;
    if (node.id !== undefined) {
      if (tag === "image") images.add(node.id);
      if (tag === "style") styleElements.add(node.id);
    }
    if (node.type === 2) attrs(node.attributes, tag);
    else if (node.type === 3) {
      if (node.id !== undefined)
        inStyle ? styleTexts.add(node.id) : styleTexts.delete(node.id);
      if (inStyle && node.textContent) node.textContent = css(node.textContent);
    }
    for (const child of node.childNodes ?? []) walk(child, tag === "style");
  };
  return <E extends { type: number; data?: unknown }>(events: E[]) => {
    if (on.size === 0) return events;
    for (const e of events) {
      if (typeof e.data !== "object" || e.data === null) continue;
      if (e.type === fullSnapshot) {
        walk((e.data as { node?: Node }).node, false);
        continue;
      }
      if (e.type !== incremental) continue;
      const d = e.data as Incremental;
      switch (d.source) {
        case mutation:
          for (const add of d.adds ?? [])
            walk(
              add.node,
              add.parentId !== undefined && styleElements.has(add.parentId),
            );
          for (const t of d.texts ?? [])
            if (t.value && t.id !== undefined && styleTexts.has(t.id))
              t.value = css(t.value);
          for (const change of d.attributes ?? [])
            attrs(
              change.attributes,
              change.id !== undefined && images.has(change.id)
                ? "image"
                : undefined,
            );
          break;
        case styleSheetRule:
          for (const add of d.adds ?? [])
            if (add.rule) add.rule = css(add.rule);
          if (d.replace) d.replace = css(d.replace);
          if (d.replaceSync) d.replaceSync = css(d.replaceSync);
          break;
        case styleDeclaration:
          if (d.set?.value) d.set.value = css(d.set.value);
          break;
        case adoptedStyleSheet:
          for (const s of d.styles ?? [])
            for (const r of s.rules ?? []) if (r.rule) r.rule = css(r.rule);
          break;
      }
    }
    return events;
  };
}
