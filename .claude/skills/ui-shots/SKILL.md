---
name: ui-shots
description: Screenshot Dock's UI (desktop and phone, dark) on a seeded fake-runtime daemon and attach the images to a pull request. Use for any change a person would see in web/ (pages, copy, layout), to check it yourself and to show it in the PR, and to find which route a feature someone names lives on.
---

# ui-shots

Reviewers check a UI change by its screenshots, so every PR that changes
what people see in the UI carries them.

## Find the page

`docs/feature-map.md` maps what people call a feature ("the Run tab",
"Builders", "the queue panel") to its route, code and `dock` commands. Keep
`$org`, `$project`, `$environment` and `$service` as written (they become
the seed's); replace any other `$param` with a real value, or the route
fails as Not found.

## Check first, as text

```sh
node web/scripts/shots.ts --check '/$org/$project/$environment/$service/run'
```

Use `--check` while you work: about 1 KB per route (an outline of the
main region, `FAIL:` lines for console errors, exceptions, failed or 5xx
requests, accessibility problems, and pages or tables too wide for their
place or with squeezed text; `warn:` for 4xx), exit 1 on a FAIL, 2 to 3
seconds per run once devd is up. Put `data-wide` on a table's box that is
meant to scroll. Read images only when the look
itself is the question (layout, spacing, colour), and to shoot for the PR.

## Shoot

From the repo root (needs Go, `pnpm install` in web/, and a Chrome or
Chromium: `CHROME`, an installed one, or Playwright's headless shell):

```sh
node web/scripts/shots.ts '/$org/$project/$environment/$service/run' '/console/builders'
```

- Each route is shot at desktop and phone width into `.data/shots/`
  (`<route>.desktop.png`, `<route>.phone.png`; older shots are removed each run). Look at
  them (Read the PNGs) before you attach them: you are the first reviewer.
- `$org/$project/$environment/$service` become the seed's `acme/shop/production/web`;
  `--param service=db` picks another (shop has web, api, worker, db, cache).
- `--ui dev` (default) serves web/src through Vite, so your edits show
  without a build; `--ui built` shows the embedded web/dist (`make web` first).
- `--video` adds `flow.webm`, the routes one after another. `--hold` keeps
  it all running and prints the URL and password, for poking around.
- A line naming errors means the page threw or logged console errors: fix
  them or say why in the PR.
- Both modes use this worktree's devd (`scripts/dev/devd`: free ports, its
  own data dir and HOME, never your `dock` contexts). `--check` starts it
  when needed and leaves it up (`scripts/dev/devd down` stops it);
  screenshots use devd only while it is healthy and current, and
  otherwise boot a throwaway one that stops with them (devd left as is,
  so what you changed in it won't be in the images). `--help` lists the rest.

## Attach to the PR

```sh
web/scripts/shots-publish.sh <pr-number>            # NOTE="what to look at" to add a line
```

It commits the images to `refs/shots/pr-<N>` (outside every branch: clones
don't fetch it and the PR's diff stays free of binaries) and comments on
the PR with each route's shots side by side. Never commit images to a
branch: `scripts/ci/no-binaries.sh` fails on them. After a fix, shoot and
publish again; the new comment shows the new state.
