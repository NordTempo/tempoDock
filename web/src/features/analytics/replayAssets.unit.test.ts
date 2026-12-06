// The replay's asset rewriter: addresses on the site's hostnames go
// through Dock, everything else stays as recorded.
import assert from "node:assert/strict";
import { test } from "node:test";
import { assetRewriter } from "./replayAssets.ts";

const proxied = (u: string) => `/asset?org=acme&url=${encodeURIComponent(u)}`;

test("images, srcsets, styles and fonts on the site's hostnames go through Dock", () => {
  const img = "https://shop.example.com/logo.png";
  const font = "https://shop.example.com/f.woff2";
  const image = {
    type: 2,
    tagName: "img",
    attributes: { src: img, srcset: `${img} 1x, https://cdn.example/a.png 2x` },
  };
  const style = {
    type: 3,
    textContent: `@font-face{src:url("${font}")}`,
  };
  const link = { type: 2, tagName: "a", attributes: { href: img } };
  const rule = { rule: `.h{background:url(${img})}` };
  assetRewriter("/asset?org=acme", ["shop.example.com"])([
    {
      type: 2,
      data: {
        node: {
          type: 0,
          childNodes: [
            image,
            { type: 2, tagName: "style", childNodes: [style] },
            link,
          ],
        },
      },
    },
    { type: 3, data: { source: 8, adds: [rule] } },
  ]);
  assert.equal(image.attributes.src, proxied(img));
  assert.equal(
    image.attributes.srcset,
    `${proxied(img)} 1x, https://cdn.example/a.png 2x`,
  );
  assert.equal(style.textContent, `@font-face{src:url("${proxied(font)}")}`);
  // A link's address is where it goes, not something the page loads.
  assert.equal(link.attributes.href, img);
  assert.equal(rule.rule, `.h{background:url(${proxied(img)})}`);
});

test("other hosts, data URLs and a lookalike host stay as recorded", () => {
  const recorded = {
    src: "https://shop.example.com.evil/a.png",
    poster: "data:image/png;base64,AAAA",
    style: "background:url(https://cdn.example/b.png)",
  };
  const attributes = { ...recorded };
  assetRewriter("/asset", ["shop.example.com"])([
    { type: 3, data: { source: 0, attributes: [{ attributes }] } },
  ]);
  assert.deepEqual(attributes, recorded);
});

test("data URLs in a srcset, fragments, !important styles and SVG image changes", () => {
  const rewrite = assetRewriter("/asset", ["shop.example.com"]);
  const sprite = "https://shop.example.com/icons.svg#check";
  const img = "https://shop.example.com/a.png";
  const image = {
    id: 7,
    type: 2,
    tagName: "image",
    attributes: { href: sprite },
  };
  const srcsetAttrs = { srcset: `data:image/png;base64,AAAA 1x, ${img} 2x` };
  const bare = { srcset: `${img}, ${img} 2x` };
  const style = { background: [`url(${img})`, "important"] };
  const change = {
    id: 7,
    attributes: { href: img } as Record<string, unknown>,
  };
  const link = { id: 8, attributes: { href: img } as Record<string, unknown> };
  rewrite([
    { type: 2, data: { node: { type: 0, childNodes: [image] } } },
    {
      type: 3,
      data: {
        source: 0,
        attributes: [
          { id: 9, attributes: srcsetAttrs },
          { id: 9, attributes: bare },
          { id: 9, attributes: { style } },
          change,
          link,
        ],
      },
    },
  ]);
  const proxy = (u: string) => `/asset?url=${encodeURIComponent(u)}`;
  assert.equal(
    image.attributes.href,
    `${proxy("https://shop.example.com/icons.svg")}#check`,
  );
  assert.equal(
    srcsetAttrs.srcset,
    `data:image/png;base64,AAAA 1x, ${proxy(img)} 2x`,
  );
  assert.equal(bare.srcset, `${proxy(img)}, ${proxy(img)} 2x`);
  assert.deepEqual(style.background, [`url(${proxy(img)})`, "important"]);
  assert.equal(change.attributes.href, proxy(img));
  assert.equal(link.attributes.href, img);
});

test("CSS: quoted addresses with parentheses, any case, strings, comments, escapes", () => {
  const rewrite = assetRewriter("/asset", ["shop.example.com"]);
  const hero = "https://shop.example.com/hero(1).png";
  const img = "https://shop.example.com/a.png";
  const proxy = (u: string) =>
    `/asset?url=${encodeURIComponent(u).replace(/[()]/g, (c) => (c === "(" ? "%28" : "%29"))}`;
  const set = {
    value: [
      `url( "${hero}" ) URL( ${img} )`,
      `content:"url(";/* url( */ background:url(${img})`,
      `url("https://shop.example.com/\\"q.png") myurl(${img})`,
      `url("https://shop.example.com/\\" url(${img})") url("${img}" x)`,
      `url("${img}"`,
    ].join(";"),
  };
  rewrite([{ type: 3, data: { source: 13, set } }]);
  assert.equal(
    set.value,
    [
      `url( "${proxy(hero)}" ) URL( ${proxy(img)} )`,
      `content:"url(";/* url( */ background:url(${proxy(img)})`,
      `url("https://shop.example.com/\\"q.png") myurl(${img})`,
      // An escaped quote doesn't end the address, and an address the
      // ")" doesn't follow stays as recorded.
      `url("https://shop.example.com/\\" url(${img})") url("${img}" x)`,
      `url("${img}"`,
    ].join(";"),
  );
});

test("text under a <style> is CSS, in snapshots, added nodes and later changes", () => {
  const rewrite = assetRewriter("/asset", ["shop.example.com"]);
  const img = "https://shop.example.com/a.png";
  const proxied = `url(/asset?url=${encodeURIComponent(img)})`;
  const styleText = { id: 3, type: 3, textContent: `url(${img})` };
  const pageText = { id: 5, type: 3, textContent: `url(${img})` };
  const added = { id: 6, type: 3, textContent: `url(${img})` };
  const texts = [
    { id: 3, value: `url(${img})` },
    { id: 5, value: `url(${img})` },
    { id: 6, value: `url(${img})` },
  ];
  rewrite([
    {
      type: 2,
      data: {
        node: {
          type: 0,
          childNodes: [
            { id: 2, type: 2, tagName: "style", childNodes: [styleText] },
            { id: 4, type: 2, tagName: "p", childNodes: [pageText] },
          ],
        },
      },
    },
    {
      type: 3,
      data: { source: 0, adds: [{ parentId: 2, node: added }], texts },
    },
  ]);
  assert.equal(styleText.textContent, proxied);
  assert.equal(added.textContent, proxied);
  assert.deepEqual(
    texts.map((t) => t.value),
    [proxied, `url(${img})`, proxied],
  );
  // Text outside a <style> is page text, not CSS.
  assert.equal(pageText.textContent, `url(${img})`);
});

test("wildcard domains, whole-sheet replacements, and text moved out of a <style>", () => {
  const rewrite = assetRewriter("/asset", ["*.tempo.run"]);
  const img = "https://shop.tempo.run/a.png";
  const proxied = `url(/asset?url=${encodeURIComponent(img)})`;
  const deep = "https://a.b.tempo.run/a.png";
  const sheet = {
    source: 8,
    replace: `.a{background:url(${img})} .b{background:url(${deep})}`,
    replaceSync: `.c{background:url(${img})}`,
  };
  const moved = { id: 3, type: 3, textContent: "" };
  const texts = [{ id: 3, value: `url(${img})` }];
  rewrite([
    {
      type: 2,
      data: {
        node: {
          type: 0,
          childNodes: [
            { id: 2, type: 2, tagName: "style", childNodes: [{ ...moved }] },
          ],
        },
      },
    },
    { type: 3, data: sheet },
    // The text node moves to a <p>; its later text is page text.
    {
      type: 3,
      data: { source: 0, adds: [{ parentId: 4, node: moved }], texts },
    },
  ]);
  assert.equal(
    sheet.replace,
    `.a{background:${proxied}} .b{background:url(${deep})}`,
  );
  assert.equal(sheet.replaceSync, `.c{background:${proxied}}`);
  assert.equal(texts[0]?.value, `url(${img})`);
});
