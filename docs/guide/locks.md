# Locked environments

An admin can lock an environment, typically production once people use it
(`dock environment lock production`, or Lock in the `···` of the project page). Tokens
can still read everything there, but every change they try (deploys,
rollbacks, restarts, variables, settings, domains, volumes) fails with
`environment_locked` (HTTP 423, exit code 5) and becomes an **access
request**:

```text
$ dock env set PRICE=42 --reason "launch prices"
error: environment shop/production is locked: setting variables waits for an admin's approval as access request #12. ...
$ dock request wait 12
```

- The request holds the exact call and its arguments. An admin sees it in
  the web UI in the Inbox (and gets an alert), and approves or rejects
  it with a comment. Approved, it runs as your token, through every check
  it would pass then, and the audit log names both of you.
- `--reason` on any command (MCP: `request_access`'s `reason`) tells the
  admin why. Retrying the same call joins the same request; don't retry.
- `dock request list|show|wait`, MCP `list_requests` and
  `wait_for_request` follow it: `wait` exits 0 when it ran, 1 when it
  failed, 3 when rejected, 4 when it expired (after 24 hours by default).
- `dock deploy` into a locked environment uploads anyway: the archive is
  checked and kept, and deployed once approved. A newer upload of the
  service replaces the one waiting. Pushes to a connected GitHub branch
  deploy as usual: they are people's merges.
- `dock deploy --image app:v2` asks for the exact image `app:v2` names
  when you ask: the request shows its registry digest next to the tag,
  and approving deploys that digest even if the tag moved since. The
  service's staged changes go along as they were asked; if they change
  before the approval, the approval fails and you deploy again to ask
  anew. If the image's registry can't be asked (offline, or private
  without credentials), nothing is asked. Deploying by digest
  (`--image app@sha256:...`) asks without the registry; the approved
  deploy still pulls from it.
- Tokens never approve, not even admin tokens and not their own requests.
  An admin can also open the environment for a while instead.
- Data panel changes in a locked environment are changesets for an admin
  to approve, as on production.
- `dock environment lock production --people` holds people's changes too:
  only its approvers (Approvers, Full access) change it directly, and
  everyone else's change, and every GitHub push, waits for them as an
  access request.
