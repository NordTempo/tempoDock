# web

Dock's UI: one pnpm project (`index.html`, `src/`, `vite.config.ts`),
built into `dist/` and embedded into the `dock` binary. `pnpm dev` runs
it with hot reload.

## Dock's UI

```
src/routes/     file-based routes (TanStack Router, auto code splitting);
                routeTree.gen.ts is generated, never edit it
src/api/        openapi-fetch client over schema.d.ts (generated), SSE
src/data/       shared query keys and queries, mutations, live events
src/features/   one folder per area; a feature's own queries go in its
                data.ts (see features/org/data.ts)
src/shell/      sidebar, command palette, keyboard shortcuts, org context
src/ui/         the small kit (kit.tsx), Dialog, formatting, the named
                hooks (hooks.ts) that stand in for effects and timers
src/recorder/   Dock Analytics' session recorder (ADR 0037), not part of
                the UI: `pnpm build:recorder` writes it to
                internal/analytics/ingest/recorder/r.js, which is committed
lint/           Biome plugins (GritQL) for what its own rules can't say
tests/          dev-only browser fixtures (`*.html`, with `*.test.ts(x)`
                under src/); open them under `pnpm dev`, see tests/README.md.
                Pure functions are tested in `*.unit.test.ts` next to them
                instead (node:test, imports with `.ts`): `pnpm check` runs those
```

- Types come from `src/api/schema.d.ts` (`components["schemas"][...]`)
  or `src/data/types.ts`. Never redeclare an API shape. After an API
  change, `make generate` from the repo root.
- Biome refuses raw effects, timers, polling and `useMutation`; its
  messages name what to use instead (`src/ui/hooks.ts`,
  `src/data/action.ts`, `src/data/watch.ts`). Live data comes from
  `src/data/live.ts`, which patches or invalidates the query cache from
  `/api/v1/events`; a new event type is handled there (or in its
  feature's data.ts).
- A `useAction` touches only the cache subtrees the action changes, the
  same ones its audit event invalidates in `live.ts`; while it runs,
  live.ts leaves those to it, so an `invalidateQueries` of your own after
  it fetches twice. A call that changes nothing cached touches `() => []`,
  one whose answer replaces a query sets it in mutationFn, and a streamed
  query run goes through `settling`. `src/data` is in the initial bundle:
  a mutation only one screen uses lives in that screen's feature.
- A route's `beforeLoad` also runs when a hovered link preloads it: change
  nothing global there (the org, the console flag, the query cache) while
  `preload` is true (`tests/org-switch.html`).
- Every server action the CLI has is in the UI too, and the button shows
  its CLI equivalent (`Act` with `cli`).
- A new audit action gets its words in `features/audit/AuditTable.tsx`
  (`words`) in the same change; without them Activity shows the raw key.
- Heavy code loads with what opens it: dialogs and editors are `lazy()`
  (see `features/create/open.tsx`). `make perf` holds the initial JS, CSS
  and fonts to a budget. Only a route's components are code-split:
  `beforeLoad`, `loader` and `validateSearch` go into the initial bundle
  with everything they import, so a check that needs a big module belongs
  in the component.
- A route's search is its `validateSearch` result laid over the raw
  parameters, so a key it leaves out keeps its raw value. Name every key
  and set a dropped one to `undefined`, never `cond ? { key } : {}`.
- Secret inputs set `autoComplete` (`src/ui/secretInputs.unit.test.ts`;
  `off` on a text input or textarea).
- Help (`features/help`): a new page gets its topic in `where.ts` if its
  parent's isn't right, and a new feature a topic in `topics.ts`, short:
  the rows' `dock` commands are run against the real CLI in
  `internal/cli`'s tests and the guide links against `docs/guide`.
- Styling per `docs/design/README.md`: style A, Tailwind theme tokens
  instead of literal colors, no em dashes in copy, no repainting
  animations.

## The data panel

`src/features/data/` (style G, `g.css`) reaches its server only through a
`DataSource` (`api.ts`) given by `DataSourceContext`: Dock's is
`source.ts`, the fixtures bring their own. Keep the panel's components
free of Dock's bindings (`source.ts`).

`pnpm check` typechecks, runs Biome and fails if the generated API client,
the committed recorder or `docs/feature-map.md` (`scripts/featuremap.ts`,
from help, the routes and the console's navigation) is stale.
