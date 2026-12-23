# Nightly channel

Status: accepted (decided by the agent, asked for by Saile)

## Context

Every change on main reaches everyone at the next release, and the first
server to run it is a user's. Dock has users now, so we want to run what
is on main on our own production for a few days before it is released:
a nightly build our prod follows, and releases cut from builds that
soaked there.

## Decision

| Topic | Decision |
|---|---|
| What a nightly is | A GitHub pre-release `vX.Y.Z-nightly.YYYYMMDD` of main's newest commit whose ci passed, where `vX.Y.Z` is the version `scripts/release/cut` would give the next release. A second one the same day is `.2`. Semver puts it above every earlier release and below `vX.Y.Z` itself |
| Who publishes | `.github/workflows/nightly.yml`, when ci passes on main and twice an hour (and by hand), at most one an hour, runs `scripts/release/cut --nightly`: it pushes the tag, which starts `release.yml`. Nothing new since the last release, or a commit already released or published, publishes nothing |
| Tags | Only admins may make `v*` tags (`release-tags`), and GitHub lets neither a workflow's token nor GitHub Actions past a repository ruleset. The tag goes out with a write deploy key, `NIGHTLY_DEPLOY_KEY`, a secret of the `nightly` environment that only runs on main. `release-tags` excludes `v*-nightly.*`; the `nightly-tags` ruleset covers them, bypassed by admins and deploy keys. Leaving nightly tags open to write access was tried and undone the same day: `release.yml` runs from the tagged commit, so a tag on a branch whose `release.yml` skips the ci check would get a signed build. A push with the key starts `release.yml` itself; `cut --nightly` starts it only if no run shows up |
| The build | `release.yml`: same build, signature, attestation and asset list. Pre-releases skip the Homebrew tap, the GitHub Action and the demo image |
| Not gated on e2e | `e2e/nightly.sh` has failed every night for weeks on flaky scenarios and the perf bench; gating on it would publish nothing. ci on main gates, as for a release, and our prod is the soak |
| Retention | All but the newest 70 nightlies (by version) are deleted by every run, published or not: the release through the API, the tag with a push of the deploy key. The updater lists 100 releases, so 70 nightlies leave room for 30 releases. Kept by count, not age: 70 is about four days at the busiest so far (seventeen a day) and just under three at one every hour. A server on an older nightly can no longer download that nightly's assets (the analytics store, `dock self-update` to the server's version) until it updates |
| Channel | A platform setting, `stable` (default) or `nightly`: `dock update channel`, `PUT /api/v1/update/channel`, audited as `platform.update_channel`. It decides alone which releases `dock update` offers; running a pre-release no longer shows pre-releases by itself, so a control plane switched back to stable keeps its nightly until a newer release |
| Updating | Nothing updates by itself: `dock update apply` takes the newest the channel offers |
| Elsewhere | install.sh, cli.sh, `dock self-update --latest`, the tap and the action follow GitHub's latest release, which skips pre-releases. A CLI following a server on a nightly installs that nightly |

## Consequences

- Our prod switches once with `dock update channel nightly` and then
  updates to the newest nightly from the console or `dock update apply`.
- A release is still cut from main by `scripts/release/cut`; picking the
  commit a nightly soaked on is `--sha`.
- Later: release branches for patch releases that leave main's features
  out, and automatic nightly updates if clicking update daily gets old.
- The console's Updates page lists nightlies (they carry `prerelease`)
  but has no channel switch yet.

## Amendment 2026-12-13: every 4 hours

Saile asked for builds every 4 hours instead of once a night, published
only when main changed (as before: a commit with a nightly or release
publishes nothing, so a quiet run takes seconds). A busy day can publish
six, so retention went from 30 days to the newest 42 nightlies (a busy week). Tags stay
`vX.Y.Z-nightly.YYYYMMDD`, with `.2` and up for more that day.

## Amendment 2026-12-23: every hour, when ci passes

Saile asked for hourly builds. GitHub starts scheduled runs late and
drops some: the ones set to every 4 hours came 4 to 21 hours apart. So ci
passing on main starts a run, and `cut --nightly --every 1h` publishes
nothing within an hour of the last nightly. What that held back goes out
at the next timer run, set to twice an hour, or the next time ci passes.
A run by hand has no limit.

A busy day can publish seventeen, so the newest 70 are kept, not 42. More
would not do: servers already installed read only GitHub's newest 100
releases, and nightlies would push the stable ones off that list.
