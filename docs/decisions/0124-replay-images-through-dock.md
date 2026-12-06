# 0124: A replay's images and fonts through Dock

Status: accepted (2026-12-05)

## Context

A session replay ([0037](0037-analytics.md)) rebuilds the recorded
page in a frame inside the console. rrweb records the page's markup and
its same-origin stylesheets, but not images or fonts: it records their
addresses, absolute, on the site's own hostnames. The console's
Content-Security-Policy (`img-src 'self' data:; font-src 'self' data:`)
applies to that frame too, so none of them loaded. On real sites a
replay showed the text in fallback fonts, with no images or
backgrounds, and looked nothing like the page.

Loosening the console's policy (`img-src https:`) would let any page the
console shows load from anywhere, would make the viewer's browser reach
a site from a recording visitors can forge, and would leak who watches
replays to third parties.

## Decision

**The daemon fetches them.** `GET .../sites/{site}/asset?url=` fetches
one address and passes it on when it is an image or a font. The player
rewrites every image and font address of the recording on one of the
site's hostnames to it before rrweb sees the events: `src`, `srcset`,
`poster`, an SVG `<image>`'s `href`, inline styles, inlined stylesheets
(`_cssText`, `<style>` text) and the stylesheet rules, declarations and
adopted sheets added later. Other hosts' addresses stay as recorded and
stay blocked.

**Bounded like the tracking check.** The address must be on one of the
site's hostnames in the environment the caller may read, or one label
under one of its wildcard domains, compared with its port, so a
recording can't send the daemon anywhere else. It uses
the tracking check's client and its egress guard after DNS: public
addresses, plus the private ranges the operator lets apps reach
(`[network] allow_private`), which any deployer reaches with an app
already; never this server or link-local addresses. No redirects are
followed, and each fetch has 5 seconds. A response must be 200, an
image or font media type and at most 8 MB (refused by its length, cut
off past it). It is streamed, never held. At most 8 fetches run at
once on the daemon; more wait their turn, up to 10 seconds, so a
replay with many images can't pile up connections or waiting requests.
Access is checked before the wait and again after it. Scope read with the replays permission: who
may watch a replay may load what it shows.

**Not in the public demo.** The demo connects nowhere a visitor points
it ([0100](0100-public-demo.md)), and its sites aren't real hosts, so
the endpoint answers 404 there before fetching anything.

**Safe to open on its own.** The response carries `nosniff` and the
API's policy (`default-src 'none'`), so an SVG opened at its address
runs nothing and loads nothing. Like the rest of the API it is
`no-store`: its address names no account, so a cached copy could reach
another account signed in to the same browser. A replay watched again
fetches its images again. Sending one may take 30 seconds; a client
that stops reading gives its fetch slot back then.

## Consequences

- A replay shows the site's own images, backgrounds and web fonts as
  the page has them now, not as they were when recorded: an image
  removed since is missing.
- Third-party images and fonts (a CDN, Google Fonts, YouTube
  thumbnails) still don't show. Allowing them would make the daemon
  fetch addresses visitors choose; a later step could allow named hosts
  per site.
- Stylesheets rrweb couldn't inline (another origin's) don't load
  either; the same later step would cover them.
- A site behind Dock login protection answers the daemon with its login
  page, which isn't an image: those replays stay without images.
