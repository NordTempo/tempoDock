# Watch paths

Status: accepted (decided by the agent, asked for by Saile)

## Context

A service connected to a repository deploys on every push to its branch
([0018](0018-git-push-deploy.md), [0031](0031-github-app.md),
[git hosts](2026-12-15-git-hosts.md)). With `--dir`, a push whose
commits change nothing in that directory was already ignored. That
covers one shape of monorepo only: a service that also builds from a
shared package (`packages/ui`), or one whose directory holds docs that
shouldn't deploy it, had no way to say so. And an ignored push left a
trace only in `last_event`, which the next delivery overwrites, so
"why didn't my push deploy?" had no answer an hour later.

## Decision

| Topic | Decision |
|---|---|
| Setting | `watch` on the git connection (migration 0161): globs, one per line, at most 50 of up to 255 characters. Set with `dock git connect --watch` (repeatable; `--no-watch` clears), `PUT …/git` `watch` (omitted keeps, `[]` clears), Settings › Source, the MCP tool `set_watch_paths`, and the project file's `git.watch` (exported, compared by plans) |
| Default | Empty watches the connection's `dir`, or the whole repository without one: the behavior before this |
| Patterns | From the repository root, not from `dir`, so a shared package outside it can be named. `**` is any number of directory levels, `*` `?` `[…]` stay inside one (Go's `path.Match`). A pattern without wildcards is a file or a directory and everything under it. `!` in front excludes: a file is watched when it matches an include and no exclude. With only excludes, `dir` (or everything) is the include, so `!**/*.md` alone means "this directory, but not its docs" |
| Replace, not add | Includes replace `dir` rather than add to it: one rule, visible in one place, and a service may watch less than its build context |
| Which files | The file lists of the push's commits (added, removed, modified). When they're unknown (no commits listed, GitHub's 2048 cap, GitLab's 20, Gitea's `total_commits` above what it lists) the push deploys. So does a push that changes no file at all: `git commit --allow-empty` is how people ask for a deploy |
| Skipped pushes | A push to the branch whose files are all unwatched is recorded in `git_skips` (commit, author, a reason naming up to two files, time), newest 20 per connection, deleted with the connection. `GET …/git` returns them as `skipped`; History lists them, `dock git status` prints the newest 5, MCP `git_source` summarizes them. The delivery answer and `last_event` say `skipped` too. Other ignored deliveries (other branches, tags, the commit already live) aren't recorded: in webhook mode every push to every branch arrives, and those would bury the skips that matter |
| Manual deploy | `dock git deploy --ref <sha>`, Deploy in History and MCP `deploy_commit` never look at watch paths (they never did look at `dir`). Deploying a skipped commit removes its skip row, so History doesn't show the same commit as both skipped and deployed |
| Previews | A pull request builds a service's preview when it changes a watched file, the same test as a push |
| Compose environments | Out of scope: an environment following a Compose file has no per-service connection to hold paths |

## Not done

- Watch paths in `dock.toml`. The push decision happens before Dock has
  the commit's files, so reading them from the repository would cost an
  API call per push and service. The connection (and the project file)
  is where they live.
- A commit status for a skipped push. Statuses on the deploy branch
  don't gate anything, and "skipped" from every service a push doesn't
  touch would fill the commit's checks.

## Consequences

- One push to a monorepo with ten services records up to nine skips:
  two small writes each, pruned to 20 rows per connection.
- Matching is in memory: about 8 µs for a 20-commit push of 60 files
  against three patterns (`BenchmarkSkipReason`), once per delivery.
