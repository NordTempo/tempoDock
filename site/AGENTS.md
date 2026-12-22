# site

Tempo Dock's landing page ([ADR 0067](../docs/decisions/0067-landing-site-and-console-address.md)):
Astro, Tailwind, built to static HTML, served by Caddy (`Dockerfile`,
`Caddyfile`). Its own pnpm project, separate from `web/`. Every page loads
Dock Analytics' script (`/_dock/a/s.js` in `src/layouts/Page.astro`, served
by Dock's edge, not the site); beyond that the home page ships no client
JavaScript and the docs pages ship one script, their search palette
(`DocsSearch.astro`).

```sh
pnpm dev     # hot reload on :4321
pnpm check   # astro check (types), Biome and the search tests
pnpm build   # dist/
docker build site   # the image, built from site/ as Dock builds it
```

- The home page is one day on a server, a `Moment` per time of day: a
  feature gets a place in it only when the day needs it, else a word in
  `OtherDays.astro`. Its moments agree with each other: what 14:03 breaks
  is what 14:05 to 14:08 fix (`Incident.astro`).
- Keep it static. Interactions are CSS (14:03's picker is `:has()` on
  radios).
- Numbers on the page come from `docs/performance.md`; change them together.
- Terminal examples use real CLI commands and messages.
- Copy: short sentences, no em dashes, no ADR citations (they are for
  agents; say what Dock does). True black, white text, the
  feature colours from `src/styles/global.css` (`src/tones.ts`).
- The docs (`/docs`, `/docs/<guide>`) are `docs/guide/*.md`, rendered at
  build time from where they are (`src/content.config.ts`): never copy
  guide text into `site/`. The guide's README lists every page in
  sections; `tasks` in `src/docs.ts` groups those by what people are
  doing. A page missing from the README, or a section missing from
  `tasks`, fails the build.
  `src/markdown.ts` turns the guide's links into site or GitHub links and
  its shell blocks into commands to copy. The image build fetches
  `docs/guide` from `main` (`Dockerfile`; CI's build passes `GUIDE_REF`,
  the commit under test), and Dock deploys the site on pushes that touch
  `site/`: a change to the guide alone goes live with the next site
  deploy.
- Search runs in the browser over `/docs/search.json`, every page's
  sections as text, built with the site (`src/search.ts`).
  `src/search.test.ts` holds queries people type and the page each must
  find first: a search that should find something gets a line there.
- `public/install.sh` and `public/cli.sh` are what the one-line installs
  run: one POSIX sh script, the same but for its `script=` line, that
  checks the latest release's install script against the signed
  `SHA256SUMS` and runs it. Change `install.sh`, then make `cli.sh` from
  it (the `sed` in `internal/update/bootstrap_test.go`, which tests
  both). Raise `minimum` when a release fixes the install scripts. The
  release keys are `internal/update/sign.go`'s.
- Addresses (repository, early access email) live in `src/site.ts`. The
  site never links or redirects to NordTempo's own console; example
  hostnames in the guide are fine. A path the site doesn't have gets its
  404 page (`src/pages/404.astro`).
