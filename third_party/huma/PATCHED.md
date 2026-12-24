# Huma v2.39.1, patched

A copy of [github.com/danielgtaylor/huma/v2](https://github.com/danielgtaylor/huma)
v2.39.1 (MIT, see LICENSE.md), wired in by the `replace` in the root
`go.mod`. Only the packages Dock builds or tests with are kept; tests and
docs are dropped.

Two changes. In `huma.go`, `Register`'s body moved into the
non-generic `register`, which takes the input and output types as
`reflect.Type`. Upstream, Go stencils the whole body (about 25 KB of code
and metadata) once per input/output shape, which cost bin/dock 9.6 MB for
its ~330 operations. Now each operation adds a small wrapper.

And `Config.NoResponseDocs` (`api.go`, read in `register`) leaves response
schemas, headers and errors out of the OpenAPI document. Upstream always
builds them, about 7 MB of the idle daemon, and only the document reads
them.

To update Huma: copy the new release's non-test sources over these, keep
the packages listed by
`go list -deps -test ./... | grep danielgtaylor/huma`, and re-apply the
split (search for `func register(`) and `NoResponseDocs`. Drop this copy if upstream makes
`Register` non-generic and can skip response schemas.
