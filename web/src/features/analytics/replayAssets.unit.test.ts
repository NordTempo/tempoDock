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
    isStyle: true,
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

test("quoted CSS addresses with parentheses, escapes, and later <style> text", () => {
  const rewrite = assetRewriter("/asset", ["shop.example.com"]);
  const hero = "https://shop.example.com/hero(1).png";
  const img = "https://shop.example.com/a.png";
  const proxy = (u: string) =>
    `/asset?url=${encodeURIComponent(u).replace(/[()]/g, (c) => (c === "(" ? "%28" : "%29"))}`;
  const styleText = { id: 3, type: 3, isStyle: true, textContent: "" };
  const plainText = { id: 4, type: 3, textContent: "" };
  const css = `.a{background:url( "${hero}" )} .b{background:url( ${img} )} .c{background:url("https://shop.example.com/\\"q.png")}`;
  const texts = [
    { id: 3, value: css },
    { id: 4, value: `url(${img})` },
  ];
  rewrite([
    {
      type: 2,
      data: { node: { type: 0, childNodes: [styleText, plainText] } },
    },
    { type: 3, data: { source: 0, texts } },
  ]);
  assert.equal(
    texts[0]?.value,
    `.a{background:url( "${proxy(hero)}" )} .b{background:url( ${proxy(img)} )} .c{background:url("https://shop.example.com/\\"q.png")}`,
  );
  // Text outside a <style> is page text, not CSS.
  assert.equal(texts[1]?.value, `url(${img})`);
});
