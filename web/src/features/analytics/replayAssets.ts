// A replay's images and fonts through Dock (ADR 0124). The console's
// Content-Security-Policy keeps the replay's frame from loading anything
// from the recorded site's hosts, so the player points every image and
// font address on one of the site's hostnames at the site's asset
// endpoint, which fetches it from the daemon. rrweb records addresses
// absolute, so only absolute ones are rewritten; other hosts' stay as
// they are, and stay blocked.

/** A serialized DOM node, as far as the rewriter reads it. */
type Node = {
  type?: number;
  tagName?: string;
  attributes?: Record<string, unknown>;
  textContent?: string;
  isStyle?: boolean;
  childNodes?: Node[];
};

/** The parts of rrweb's incremental events that carry addresses. */
type Incremental = {
  source?: number;
  adds?: { node?: Node; rule?: string }[];
  attributes?: { attributes?: Record<string, unknown> }[];
  set?: { value?: string };
  styles?: { rules?: { rule?: string }[] }[];
};

/** rrweb's event types and incremental sources, as its events number them. */
const fullSnapshot = 2;
const incremental = 3;
const mutation = 0;
const styleSheetRule = 8;
const styleDeclaration = 13;
const adoptedStyleSheet = 15;

/** CSS url() references, quoted or not. */
const cssURL = /url\(\s*(['"]?)([^'")]+)\1\s*\)/g;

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
      return on.has(new URL(raw).host)
        ? `${endpoint}${sep}url=${encodeURIComponent(raw)}`
        : raw;
    } catch {
      return raw;
    }
  };
  const css = (text: string) =>
    text.includes("url(")
      ? text.replace(cssURL, (whole, q: string, u: string) => {
          const to = url(u.trim());
          return to === u.trim() ? whole : `url(${q}${to}${q})`;
        })
      : text;
  const srcset = (text: string) =>
    text
      .split(",")
      .map((part) => {
        const [u = "", ...rest] = part.trim().split(/\s+/);
        return [url(u), ...rest].join(" ");
      })
      .join(", ");
  // An attribute's value, by its name; tag is the element's, when known.
  const attr = (name: string, value: unknown, tag?: string): unknown => {
    if (typeof value !== "string") {
      // A style change names properties: each value may hold url().
      if (name === "style" && value && typeof value === "object") {
        for (const [k, v] of Object.entries(value)) {
          if (typeof v === "string")
            (value as Record<string, unknown>)[k] = css(v);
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
  const walk = (node: Node | undefined) => {
    if (!node) return;
    if (node.type === 2) attrs(node.attributes, node.tagName?.toLowerCase());
    else if (node.isStyle && node.textContent)
      node.textContent = css(node.textContent);
    for (const child of node.childNodes ?? []) walk(child);
  };
  return <E extends { type: number; data?: unknown }>(events: E[]) => {
    if (on.size === 0) return events;
    for (const e of events) {
      if (typeof e.data !== "object" || e.data === null) continue;
      if (e.type === fullSnapshot) {
        walk((e.data as { node?: Node }).node);
        continue;
      }
      if (e.type !== incremental) continue;
      const d = e.data as Incremental;
      switch (d.source) {
        case mutation:
          for (const add of d.adds ?? []) walk(add.node);
          for (const change of d.attributes ?? []) attrs(change.attributes);
          break;
        case styleSheetRule:
          for (const add of d.adds ?? [])
            if (add.rule) add.rule = css(add.rule);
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
