# libSQL in the Data panel

Status: accepted (decided by the agent for the coordinator)

Extends [2026-12-16-clickhouse-and-libsql](2026-12-16-clickhouse-and-libsql.md)
("The Data panel"), [0072](0072-mysql-and-redis-in-the-data-panel.md)
(the panel's engines) and [0110](0110-mongodb.md) (an engine that masks
itself).

## Context

libSQL became a database template on 2026-12-16, with backups, restores
and preview copies, but the Data panel didn't read it, so its restore
drills could only say "restored and running". The templates' decision
sketched how it fits the panel; this one settles what it left open.

libSQL's server has no users. A client sends a JWT, which the server
checks against one Ed25519 public key (`SQLD_AUTH_JWT_KEY`); its claims
say read-write (`"a": "rw"`) or read-only (`"a": "ro"`). The template
derived the key from a generated password, gave the server its public
half and apps one read-write token, and kept neither the password nor the
private key. A read-only token for the panel can't be signed without one
of them.

## Decision

| Topic | Decision |
|---|---|
| Signing key | The template keeps the Ed25519 seed as a service variable, `LIBSQL_SIGNING_KEY` (URL-safe base64), next to `SQLD_AUTH_JWT_KEY` and `LIBSQL_AUTH_TOKEN`, as other templates keep `POSTGRES_PASSWORD`. It is the engine's owner credential. Storing the password instead would be the same secret under a name that suggests clients use it; they never do |
| Why a variable | The three values must move together: snapshot restores into a new service keep the template's literal variables, so a variable keeps them consistent where a separate store column would not. It grants nothing beyond `LIBSQL_AUTH_TOKEN`, which already has full access without expiry to the same database |
| Logins | Setup signs a read-only token (reads and the console) and a read-write one (commits) with the key and stores them sealed, in place of the generated role passwords (`data.SignsLogins`). The read-only token is enforced by the server: it refuses writes, `ATTACH` and pragma writes with it, whatever the statement says |
| Older services | libSQL services made before this have no key Dock can recover, so setup says to create a new service from the template and import a dump of the old one. Only nightly builds made them |
| Model | One schema, `main`. Tables page by their primary key, else (or when the key can hold NULL) by rowid; views by offset, 10 000 rows deep. Tables with a primary key are editable; rowid tables are read-only, as tables without a key are in the other engines (a rowid can change on `VACUUM`), and so are tables whose key has BLOB affinity, which keeps text `'42'` and integer `42` as two keys |
| Values | Integers are strings (64-bit), floats numbers, blobs `\x` hex. Typed values are numbers when they look like one, except in text columns; cursors keep each key's storage class, since SQLite compares by class first |
| Console | One read: `SELECT`, `WITH`, `VALUES`, `EXPLAIN`, `PRAGMA`. Queries are wrapped in a `LIMIT` one past the row cap, because the server builds a whole answer before sending it (and refuses past about 10 MB). The server has no statement timeout; the request ends at the panel's |
| Commits | One transaction on one stream, a statement per request, so nothing runs after one fails: `BEGIN`, each change (and a conflict read when one matches no row), then `COMMIT`, or `ROLLBACK` on a conflict or any early stop. Updates and deletes match the key and the old values of stored columns with `IS` and binary collation; generated columns follow from those and aren't matched, so a conflict never reads one back |
| Masking | The engine masks (`data.MasksItself`), as MongoDB's: a token can't deny a column |
| Health | None: the server keeps no statistics the panel reads. The Health tab is hidden |
| Drills | Count tables through the panel, like the other engines |

## Consequences

- The libSQL template has one more variable, which no app needs.
- libSQL services from nightly builds before this need a new service
  and a dump import to get the panel.
