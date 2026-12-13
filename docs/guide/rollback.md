# Roll back, restart, stop

## Rollback

```sh
dock releases                # newest first
dock rollback                # to the previous live release
dock rollback 41             # to a specific one
```

A rollback creates a **new** release with the old release's image and its
resolved config, through the same health-checked path. The CLI says what
it copies ("release 43 copies release 41, image ghcr.io/acme/web:1.4.1
(4be1c0ffee12), port 8080, 7 variables"), and the UI shows the same
before you confirm. That includes the old
variable values: rolling back also rolls back config, and the service's
own variables and settings (all but `image`) go back to that release's
values, so the next apply doesn't bring the newer ones back ([Variables](variables.md#who-can-see-what)
says what happens to shared ones). Only releases that
went live (`active` or `superseded`) can be rolled back to. If the image is
no longer on the server it is pulled again, which only works for images
from a registry.

## Restart

```sh
dock restart
```

Creates a new release identical to the active one: same image, same resolved
config. It does not pick up staged changes; use `dock apply` for
that.

## Stop and start

```sh
dock service stop web     # asks first; --yes in scripts
dock service start web
```

Stopping removes the service's container, freeing its memory, and its
domains answer `503` with a page saying it is stopped. Its active release,
port, volumes, domains and variables are kept, and `dock status` says who
stopped it and when. While it is stopped nothing restarts it: not daemon
recovery, drift checks or failing health checks, and it raises no alerts.
Scheduled backups skip it.

`dock service start` creates a release identical to the active one, like
`dock restart`, and follows it. The service runs again once that release
passes its health check; if it fails, the service stays stopped. Any
deploy to a stopped service also starts it when its release goes live. A server whose node is older than the control
plane answers `502` instead of the `503` page until it updates.
