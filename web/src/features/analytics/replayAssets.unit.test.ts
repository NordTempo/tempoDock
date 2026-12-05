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
