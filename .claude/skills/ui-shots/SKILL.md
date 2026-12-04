---
name: ui-shots
description: Screenshot Dock's UI (desktop and phone, dark) on a seeded fake-runtime daemon and attach the images to a pull request. Use for any change a person would see in web/ (pages, copy, layout), to check it yourself and to show it in the PR, and to find which route a feature someone names lives on.
---

# ui-shots

Reviewers check a UI change by its screenshots, so every PR that changes
what people see in the UI carries them.

## Find the page

`docs/feature-map.md` maps what people call a feature ("the Shell tab",
"Builders", "the queue panel") to its route, code and `dock` commands. Use
its routes as written.

## Shoot

From the repo root (needs Go, `pnpm install` in web/, and Playwright's
headless Chromium in `~/.cache/ms-playwright` or `CHROME`):

```sh
node web/scripts/shots.ts '/$org/$project/$environment/$service/shell' '/console/builders'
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
- It runs its own daemon on free ports with its own data dir and stops
  only what it started, so it is safe beside `make dev` and other runs.
  `--help` lists the rest.

## Attach to the PR

```sh
web/scripts/shots-publish.sh <pr-number>            # NOTE="what to look at" to add a line
```

It commits the images to `refs/shots/pr-<N>` (outside every branch: clones
don't fetch it and the PR's diff stays free of binaries) and comments on
the PR with each route's shots side by side. Never commit images to a
branch: `scripts/ci/no-binaries.sh` fails on them. After a fix, shoot and
publish again; the new comment shows the new state.
