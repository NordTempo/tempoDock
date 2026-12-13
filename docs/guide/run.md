# Run commands and shells

## Run a command

```sh
dock run -s web -- bin/rails db:seed
dock run -it -s web -- bin/rails console
dock run -s app --volumes write -- ./fix-uploads.sh
dock runs -s web                 # the last 50 runs; `dock runs show <id>` for one's output
```

Runs a one-off command in a container of its own, next to the service:
the active release's image, its variables as they are live (not staged
changes), its CPU and memory limits and the environment's private network,
so it reaches the databases the service does. The command runs with
`/bin/sh -c`, so the image needs `sh`. It never touches the running
container, and works while the service is crash looping. `-i` passes
your stdin, `-t` gives it a terminal (with `-i`, a console); `dock run`
exits with the command's exit code.

| | |
|---|---|
| Who | Scope `deploy` on the environment. A locked environment refuses tokens like any change |
| Volumes | A database's volume is never mounted (connect over the network). Another stateful service's volumes are mounted read-only (`--volumes read`, the default), not at all with `--volumes none`, or writable with `--volumes write`, next to the running service: only for storage that takes a second writer. One writer per service at a time. A writer first takes a [snapshot](databases.md#snapshots) of the volumes (the run shows its ID); a failed snapshot refuses the run, and `--no-snapshot` skips it |
| Limits | `--timeout`, default 1 hour, at most 24 hours; 4 runs per service at once. `--detach` runs it in the background (`dock runs show <id>` for its output) |
| Record | Audited as `service.run` with the command and exit code. The service's last 50 runs keep their status and the last 16 KB of output, except terminal sessions, which keep no output |
| Secrets | The service's secret values are masked in the output, live and kept, for anyone who can't reveal them (admins can), as in logs. Code you run still reads them, so running needs deploy |

The service's Run tab in the UI runs commands too (without a terminal),
and agents have the MCP tool `run_command`.

## Open a shell in the running container

```sh
dock exec web                      # a shell in what serves web now
dock exec web -- ls -la /app/tmp   # one command, run as it is
```

Opens a shell, or runs a command, inside the container of the service's
active release: its files, processes and variables as they are now. Use
it to look at what only the serving process knows; for anything else
prefer `dock run`, which leaves it alone. It takes the `shell`
permission on the environment (Full access, or the Deploy area's `shell`
level; admin with a plain scope), a locked environment refuses
tokens, and every session is in the audit log (`service.exec`) with the
release it ran in. When a session ends, Dock stops what it started in the
container where it can (the image needs `sh`, `tr` and `grep`); don't
count on it to end background work.
