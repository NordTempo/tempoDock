# internal/core

## Shape of an operation

```go
func (c *Core) DoThing(ctx context.Context, a Actor, req apitypes.DoThingRequest) (apitypes.Thing, error) {
	// 1. permission first: a.require / requireUnlimited / requireOperator,
	//    or checkProject / checkEnv once the project is loaded
	// 2. validate: invalid(...), notFound(...), conflict(...) (errors.go)
	// 3. write (c.store.Tx when it's more than one statement)
	// 4. c.audit(ctx, a, "thing.verb", p, e, target, summary)
	// 5. publish any other live event open pages patch from (bus.go)
	// 6. return apitypes values, never store rows
}
```

- Look projects up within `a.OrgID`: a user or token never sees or names
  another org's projects, tokens or audit events, live events included
  (`canSee`). An operator's action on an org goes in both logs
  (`c.auditBoth`).
- Sensitive actions (revealing secrets, creating tokens, unlocking an
  environment, accounts, 2FA, SSO) also call `a.requireRecent`.
- A permission refusal comes from the `Actor` checks (`refuse*`), which
  attach an `apitypes.Refusal`; never hand-write a forbidden error.
- What an operation leaves open past its call (a stream, a run, a tunnel)
  ends with its actor's access: register it with `c.access.watch`, and a
  write that changes what someone may do calls `c.accessChanged`.
- Anything that can show a service's variables (logs, build or run output,
  evidence) is masked for callers who can't reveal secrets (`logRedactor`,
  `redactor.writer`; `releaseRedactor` for text every reader sees). A
  scope that runs code (deploy) is not one that may read secrets.
- A new secret column is sealed with `c.box` and listed in `sealedColumns`.

## Background work

- Goroutines start through caught.go's helpers and count in `c.wg`. A
  long-lived loop recovers per item (`caught`, `c.safely`, `c.goLoop`). A
  recovered worker returns nothing: release claims in a defer, and give
  side-by-side workers an error slot whose unset value isn't success
  (`goErr`, `caughtErr`).
- Work that holds a claim (`claimService`, `lockForRestore`) releases it
  before recording its outcome: whoever reads "done" may start the next
  operation at once.
- Never write to the store while holding a mutex other paths take: claim
  the thing first (`alertEngine.hold`), read under the mutex, write
  without it.
- Background work decides from the store as it is when it runs, under the
  hold that serializes it with the request that can undo it, never from a
  row read earlier (`keepArchiver`, `driveMove`).
- A deploy's context ends when its goroutine returns: work that goes on
  afterwards runs under `c.ctx`. Read `releases.go` and `deploy.go` before
  changing the deploy flow.
- A hostname Dock serves under a base domain needs its own Cloudflare
  record on a tunnel server (there may be no wildcard): when it is made,
  when its server switches and on start, as `routeGeneratedDomains` does.

## Tests

`newHarness(t)` in `core_test.go` gives a Core on the fake runtime and a
temp SQLite with org 1; `restart` / `crash` simulate daemon restarts. Test
through exported methods, including each scope's denials. On a slow runner:
the harness's own background passes may do what the test is about to do
(wait with `eventually` / `h.settled`), a test that counts calls gives
every deadline a length that can't fire, and a check on random values
fails by chance less than once in millions of runs.
