# Approved image deploys are pinned to a digest

Status: accepted

Amends [0044](0044-environment-lock.md)

## Context

A token's image deploy into a locked environment (`dock deploy --image
app:v2`, MCP `deploy_image`) became an access request holding the call
as it was made. Approving replayed it, and the deploy pulled the tag
then. Whoever could push to the registry between the request and the
approval (the agent itself, often) could ship an image nobody approved:
the approver read "app:v2", and `app:v2` meant something else by then.
The deploy also took the service's staged changes as they were at
approval, not as they were asked. Source uploads (the archive is kept)
and held GitHub pushes (the commit is kept) were already pinned.

## Decision

**An image deploy is asked as a digest.** When a locked environment holds
an image deploy that will become a request, core resolves the image's
tag to its registry digest (`RemoteDigest` through the environment's
server, with the org's registry credentials) and files the request as
Dock's own `image` call, like `source` and `git`: args `image` (the tag
as asked, or the service's image setting as its staged changes leave
it), `image_digest`, and
`staged_changes`. A reference that already has a digest keeps it. The
Inbox and `dock request show` show the digest next to the tag; approving
deploys `image@digest`, so the release and the service's image setting
name the exact image.

**Staged changes are part of what is approved.** `staged_changes` is
`none`, or the count of the service's own staged changes (variables,
settings, volumes, its creation) and a fingerprint of them. The approved
deploy compares it again inside the transaction that applies them, and
fails with "deploy again to ask anew" if it differs; the request check
says so before anyone approves.

**No digest, no request.** If the registry can't be asked (the server
offline, the registry unreachable, a private image without credentials,
a tag that doesn't exist), the deploy is refused with that reason and no
request is filed, rather than falling back to the tag: a request that
doesn't pin the image would promise what it can't keep. Deploying by
digest (`--image name@sha256:...`) files without asking the registry;
the approved deploy still pulls from it, with the same credentials.

## Consequences

- What a person approves is what ships, whatever happens to the tag.
- Filing an image deploy request by tag asks the registry once (bounded
  at 20 seconds); a digest reference asks nothing.
- Requests filed before this change still replay as `api`/`mcp` calls
  and pull the tag until they expire (a day by default, up to the
  organization's request lifetime).
- After an approved deploy the service's image setting is pinned
  (`app:v2@sha256:...`); the daily image update check follows the tag as
  it does for templates.
