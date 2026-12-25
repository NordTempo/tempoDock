# web

## See a change in the running app

From the repository root:

```sh
node web/scripts/shots.ts --check '/$org/$project/$environment/$service/logs' /console/builders
```

Each route as text: an outline of its main region, `FAIL:` lines for
console errors, exceptions, failed or 5xx requests, accessibility
problems (unnamed controls, names that leave out what a control shows)
and layout problems (a page or table too wide for its place, squeezed
table text; at desktop, 110% zoom and phone width, and in the console
beside the Deploys panel),
`warn:` for 4xx, `ok:` when clean; exit 1 on any FAIL. Routes
come from `docs/feature-map.md`; `--all` takes every page there, as
CI's web job does, and the org's pages once more in the seed's org of
long names (`cmd/dock-demo/stress.go`). It uses this worktree's devd, a seeded
fake-runtime Dock with Vite serving `web/src`, starting it if needed, so
your edits show without a build.

- `--check` to verify a change; screenshots (the `ui-shots` skill) when
  layout or looks matter, and for the PR.
- `node web/scripts/flows.ts [flow ...]` does what people do (deploy,
  roll back, apply variables, approve a request) with a real mouse and
  keyboard, and checks the API afterwards; CI's web job runs them all.
  Changed a button, form or dialog on such a path? Run it. A new thing
  people do gets a flow there.
- `scripts/dev/devd up` prints `DOCK_URL`, `DOCK_TOKEN` and the `dock` to
  drive the same Dock from the CLI; `scripts/dev/devd down` when done.
  Don't start daemons, tokens or browsers by hand.
