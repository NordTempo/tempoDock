# internal/cli

The contract scripts and agents rely on is [docs/cli.md](../../docs/cli.md):
read it before adding a command or flag. Client commands talk to a daemon
with `apitypes` values (`get[T]`, `send[T]`, `del` on `g.connect()`'s
session).

- Print results with `g.io.Print(v, human)`: `v` is the `--json` value,
  `human` the table or text. Progress goes to stderr, silent with `--json`.
- Errors are `*output.Error` with an exit code from `output/errors.go` and
  a `Hint` naming the command that fixes it; a bad flag value found in
  `RunE` is `output.ExitUsage` (a plain `fmt.Errorf` exits 1 without a
  hint).
- `--json` shapes only ever gain fields.
- A new server action ships with its UI, or the commit says which
  follow-up adds it.

Tests: `commands_test.go` runs commands against the real API and core on
the fake runtime (`testServer`).
