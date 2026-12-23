# Templates that build from source

Status: accepted (asked by Saile)

## Context

Doop, a design canvas for people and agents, publishes its source and a
Dockerfile but no image. The [catalog's bar](2026-12-16-larger-app-catalog.md)
asked for an official image, so an app like it could only get in through
an image Dock's makers build and host. Saile didn't want a repository for
that, and Dock already builds public GitHub repositories.

## Decision

| Topic | Decision |
|---|---|
| The file | A service has `git` (the project file's own key: `repository`, `branch`, `directory`) and `commit` instead of an image. `branch` is the release tag, `commit` that tag's full commit, and the first deploy builds the commit, so a moved tag changes nothing. Only public github.com repositories |
| Using one | The service is connected to the repository as `dock git connect --mode webhook` does, with a secret nobody is shown, so no push can deploy it until someone sets a webhook up. Its first release goes through the same build as a push, in the template's deploy order |
| Updating | As for any repository source: point it at the new tag and run `dock git deploy`. Nothing updates by itself |
| Pinning | `scripts/templates pin` and `bump` handle git tags as they do images, along `track` |
| What gets in | An image is still preferred. A template builds only when the project publishes none, its own Dockerfile builds unchanged with Dock's builder, and its bases exist for linux/amd64 and linux/arm64 |

## Consequences

- The first deploy takes minutes and needs the server's builder, disk
  and access to GitHub and the package registries. A build that fails is
  retried with `dock git deploy --ref <commit>`.
- The commit pins the source, not what its Dockerfile downloads, so two
  builds of it can differ. An image pinned by digest can't.
- Organization templates get the same. Saving an environment as one still
  refuses services that build from source.
