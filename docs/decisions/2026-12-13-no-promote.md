# No promote

Status: accepted (asked for by Saile); supersedes in part [0014](0014-node-protocol.md) (section 4, promotion) and [0099](0099-one-obvious-place-for-each-feature.md) (the promote line and the Promote buttons)

## Context

`dock promote staging production` deployed the image serving in one
environment to another by digest, with the target's variables at
runtime. Two problems:

- It never checked which release is newer. When production got a fix
  that staging lacked, promoting rolled production back to staging's
  older image. Only the UI guarded this, by release age; the CLI, the API
  and the MCP tool did not, so an agent could do it.
- Variables are build args (Dockerfile `ARG`, Railpack), so an image can
  hold staging's values (`VITE_API_URL`, `NEXT_PUBLIC_*`). Promoting
  shipped them to production, where runtime variables can't fix them.

Making promote the only way into production would need variables kept
out of builds, an opt-in protected environment for single-environment
projects, hotfixes through staging and still a newer-release guard.

## Decision

| Topic | Decision |
|---|---|
| Promote | Removed: `dock promote`, `POST /v1/projects/{p}/promote`, the MCP `promote` tool, the Compare page's promote panel and `P`, the palette's promote actions, the Projects board's and the grid's Promote buttons and the Overview's promote line |
| Getting code to production | Each environment deploys on its own: a git connection per branch, `dock deploy`, or the same CI image deployed by digest to each environment (`dock deploy --image`, the GitHub Action) when the exact tested image matters, since a tag can move. A prebuilt image keeps its build-time values, so it needs settings that don't depend on the environment |
| The image copy | Clones with `--deploy`, previews and restores into a copy still deploy another environment's images (by registry digest when Dock built them, otherwise by image ID or reference), one at a time, stopping at the first failure (`copyImages` in core). Their result is `CopyResult` (`copied`, `skipped`). Without promote's same-image skip: every caller applies staged changes, which the skip never applied to |
| Stored names | The release source stays `promote` and the column `promoted_from_release_id`, since a CHECK constraint holds the source and renaming means rebuilding `releases`. The UI and CLI show it as a copy. Old audit rows `release.promote` still render; copies audit as `release.deploy` |
| Compare and the grid | Stay: two environments side by side, and the grid's newer, older or same image between columns, as information. A newer image in an earlier environment is the normal state, so it no longer ranks a project up on the Projects board |

## Consequences

- Production can't go backwards by accident; going back is a rollback.
- A production deploy builds again unless it deploys a CI image.
