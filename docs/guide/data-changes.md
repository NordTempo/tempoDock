# Change data

## Change data

Changes are changesets: row inserts, updates and deletes committed in one
transaction. Each update and delete matches the primary key and the values
you saw, so if someone changed the row meanwhile nothing is written and the
conflict is listed (exit 5). At most 500 rows per changeset; tables need a
primary key.

In the web UI, **Edit** (E) on a table makes its cells editable: click a
cell and type, or double-click it. While editing, a click doesn't open the
row's details; Space does, and Escape closes them. The changes wait beside
the table, with their SQL, until you commit or discard them.

```json
{
  "message": "fix the total of order 1041",
  "changes": [
    {"op": "update", "table": "public.orders", "key": {"id": "1041"},
     "old": {"total": "120.00"}, "new": {"total": "102.00"}},
    {"op": "delete", "table": "public.carts", "key": {"id": "77"}}
  ]
}
```

Values are strings in the database's text format, or `null`. Binary values
(Postgres `bytea`, MySQL `BLOB`, `VARBINARY`, `BIT`) are `\x` hex.

```sh
dock db apply -f changes.json --dry-run                 # the exact SQL, nothing stored
dock db apply -f changes.json                           # commit (level write) or propose
dock db apply -f changes.json --confirm production      # production asks for its name
dock db changes list --status pending
dock db changes show 12
dock db changes commit 12 --confirm production          # approvers approve proposals
dock db changes reject 12 --reason "use the refund flow"
```

With level `propose`, `apply` stores the changeset as pending and someone
with Approver or Full access there commits or rejects it. Pending changesets expire after 7 days.

### Redis keys

Redis changesets hold `key_changes` instead, all in one logical database.
Each one carries `old`, the key's type and the value you saw (`null`: not
there); the commit `WATCH`es the keys, compares, and runs the writes in
one `MULTI`/`EXEC`, so a key changed meanwhile writes nothing and is
listed as a conflict.

```json
{
  "message": "give 1042 the pro plan",
  "key_changes": [
    {"op": "hset", "db": 0, "key": "user:1042", "field": "plan",
     "value": "pro", "old": {"type": "hash", "value": "free"}},
    {"op": "expire", "db": 0, "key": "session:9f2", "ttl_ms": 3600000,
     "old": {"type": "string"}},
    {"op": "rpush", "db": 0, "key": "jobs", "value": "reindex"}
  ]
}
```

| Op | Does | `field` | `value` |
|---|---|---|---|
| `set` | Set a string (keeps its TTL) | | the string |
| `delete` | Delete the key | | |
| `expire` | `ttl_ms` milliseconds to live, `-1` removes the TTL | | |
| `hset`, `hdel` | Set or remove a hash field | the field | the value (`hset`) |
| `sadd`, `srem` | Add or remove a set member (`old.value` is `"1"` when present) | the member | |
| `zadd`, `zrem` | Add or remove a sorted set member | the member | the score (`zadd`) |
| `lset` | Set a list element | its index | the value |
| `rpush`, `lpush` | Append or prepend to a list (no `old`) | | the value |
| `lrem` | Remove the first element equal to `field` | the element | |

In the Keys view, **Edit** (E) turns the open key's value into editable
rows: change a value, remove a row, add one, set the TTL or delete the
key. Staged changes across keys of one database are reviewed beside it,
with the commands that run. Values are text up to 512 KB; change binary
values and keys named in hex with redis-cli over
[`dock connect`](data.md#connecting-from-your-machine). No rename, flush or
pattern deletes.

## Who may do what

Data access is granted like everything else in an organization: with a
role, to a group, a person or a token, on the organization, a project or
one environment, for the environment kinds you pick (see
[organizations](organizations.md)). The **Data panel** role has levels
that add up:

| Level | Allows |
|---|---|
| `schema` | Tables, columns, relations; no rows |
| `read` | Browsing and read-only SQL |
| `propose` | Changesets someone approves |
| `write` | Committing one's own changesets |
| `full` | Also seeing sensitive columns, setting the panel up and marking them |

Two more roles count here: **Sensitive columns** shows them beside a level
below full (`read` with the sensitive columns visible), and **Approver**
(like Full access) approves other people's changesets.

Every organization starts with Developers on `data:read` outside
production (other environments and previews), Viewers with nothing, and
Admins with everything through Full access. Change it in
**Settings › Data access**, which lists every grant that gives data access,
or from the terminal:

```sh
dock group grant Developers data:read --kinds production    # Developers read production too
dock grant kari@example.com data:write -p shop -e staging   # one person, one environment
dock group grant Oncall sensitive --kinds production        # see sensitive columns there
dock token grant ci data:read --kinds other,previews        # an agent
dock grant revoke 42                                        # end a grant
```

`dock db status` shows your access with the grants that give it, and
`dock can <email>` someone else's in every environment.

## Sensitive columns

```sh
dock db sensitive set users.password_hash users.email   # replaces the list
dock db sensitive list
```

`set` says which columns are no longer sensitive. In Postgres a mark also
covers the same column in the tables that share rows with the marked one:
its partitions, and the tables it inherits from or that inherit from it,
in the panel and in masked copies for previews. Unmarking it in one of
them unmarks it in all.

Table pages show sensitive columns as `(masked)`. Callers without Data
panel `full` or the Sensitive columns role there never see them: their SQL
runs as `dock_reader_masked`, which Postgres doesn't let select them.
Callers with either (admins always) reveal them per table, `dock db rows users --reveal` or Reveal in the Data
tab, and each reveal is audited (`data.reveal`). Their SQL isn't masked;
every statement is in the audit log anyway. The Schema tab suggests
columns to mark from their names (email, password, token, phone, ...).

A view reads its tables with its owner's rights, so masked callers can't
read one that could show a sensitive column: in Postgres a view or
materialized view that uses one (directly or through another view); in
MySQL and MariaDB, while any column is marked, every view. A restored copy
of a database (`dock backup restore`, a snapshot restored as a new
service) keeps the source's marks.

Marks cover the Data panel, not logs. When PostgreSQL refuses a changeset,
SQL in the panel, or a row of an import, a restore or a preview's copy, Dock
says why, and the row stays out of the database's log. That takes an owner
that is a superuser, as in Dock's template. Anything else is logged as the
app and the database write it, values included, for everyone who may read
the service's logs: errors from an app's own queries and from a move into a
shared database, and every statement when the server is set to log them
(`log_statement`).

## Agents

An organization's tokens get no data access until it is granted, on the
token or through a group it is in:

```sh
dock token create claude-shop --scope deploy --project shop
dock token grant claude-shop data:propose --kinds other,previews
```

A token never gets more than the person who made it holds there now, and
none once they leave the organization. On production `write` acts as
`propose`: an agent's changes to production data always wait for a human
to approve the exact SQL. Your own agents (`dock login`) use your access,
as far as your agent setting lets them. Agents use the same commands with
`--json`; see [agents](agents.md).

## Audit

Every query, the first page and the first reveal of a table per person (then
at most every 10 minutes), every changeset step, setup, policy change and
tunnel connection go into the audit log (`dock audit --action data.`), with the SQL kept in the
event's detail.
Your query history is read from it.
