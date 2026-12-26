# Browse and query data

Browse, query and change the data in a database service: the **Data** tab
on the service page, or `dock db` in the terminal. Both use the same API
and the same permissions, and everything is in the audit log. Who may do
what is in [Change data](data-changes.md#who-may-do-what), and how the
database is doing in [Database health](database-health.md).

Postgres 14 or newer, MySQL 8.0 or newer and MariaDB 10.6 or newer, Redis
7.0 or newer and Valkey 7.2 or newer, MongoDB 6.0 or newer, libSQL's
server (SQLite over HTTP), and ClickHouse 23.8 or newer. Redis has keys,
not tables: see [Redis and Valkey](#redis-and-valkey). MongoDB has
documents: see [MongoDB](#mongodb). libSQL logs in with tokens: see
[libSQL](#libsql). ClickHouse is read only: see
[ClickHouse](#clickhouse).

## Is it a database?

Dock detects Postgres from the image (`postgres`, `postgis/postgis`,
`pgvector/pgvector`, `timescale/timescaledb*`, `bitnami/postgresql`,
`supabase/postgres`), MySQL and MariaDB from theirs (`mysql`,
`mysql/mysql-server`, `mariadb`, `bitnami/mysql`, `bitnami/mariadb`,
`percona`), or from the template that created the service. For anything
else, say so:

```sh
dock db settings --database postgres          # or mysql, none, or detect
dock db settings --url-variable DATABASE_URL  # where the connection URL is
```

Settings apply at once and never create a release. Connection details come
from the active release: the variable `--url-variable` names (e.g.
`api.DATABASE_URL` for another service's), else the service's own
`DATABASE_URL` (MySQL: also `MYSQL_URL`, a `mysql://` URL), else the
image's own variables: `POSTGRES_USER`, `POSTGRES_PASSWORD` and
`POSTGRES_DB`; for MySQL and MariaDB `root` with `MYSQL_ROOT_PASSWORD` (or
`MARIADB_ROOT_PASSWORD`) and `MYSQL_DATABASE` (or `MARIADB_DATABASE`). A
MySQL URL or service without a database covers every user database.
The panel always dials the service's own container on its private network;
the database never gets a public port.

## Set up access

Dock never browses as the database owner. Someone with Data panel `full`
(admins have it) creates two
least-privilege roles once (template databases get them automatically):

```sh
dock db setup          # asks first; --yes skips the question
dock db status         # engine, version, status, your access and why
```

`dock_reader` reads everything (`pg_read_all_data`, read-only by default) and
runs all browsing and SQL. `dock_writer` can change rows but not the schema
and only commits changesets. Their passwords are generated, stored encrypted
in Dock and never shown; running setup again rotates them. They show up in
`\du`. Row-level security still applies to them.

On MySQL and MariaDB they are users at `'%'` (Dock connects from the
private network's gateway): `dock_reader` with `SELECT` and `SHOW VIEW` on
the app's databases, `dock_writer` with `SELECT, INSERT, UPDATE, DELETE`,
neither with anything on `mysql.*`, and each limited to 3 connections
(`MAX_USER_CONNECTIONS`). Setup needs an owner that may create users with
grants, such as `root`: a service with only `MYSQL_USER` or a random root
password needs `--url-variable` pointing at a root URL. A database created
after setup is covered by running setup again.

## Browse and query

```sh
dock db tables
dock db schema orders                                  # columns, keys, indexes
dock db rows orders -w status=paid -w total=gt:100 --order -created_at
dock db rows orders --after <cursor>                   # the next page
dock db query "select status, count(*) from orders group by 1"
dock db query -f report.sql --csv > report.csv
dock db history                                        # your past queries
dock db saved save open-orders "select * from orders where status = 'open'"
dock db saved run open-orders
```

- `--csv` writes values as they are, for scripts. A spreadsheet runs a
  cell that starts with `=`, `+`, `-` or `@` as a formula, and a database
  holds what its app's users typed: the web UI's **CSV** button (and
  Activity's **Export CSV**) puts an apostrophe before such a cell, so it
  shows as text; plain numbers stay numbers.
- Pages are keyset pages (100 rows, at most 1 000), never `OFFSET`; the
  cursor for the next one is printed on stderr. Row counts are estimates
  (`~N`); without one, small tables are counted exactly and others show
  `?`. `--count` counts exactly.
- The table list is cached for a minute. A table you name that it lacks
  (one a migration just made) is looked up again at once, and a restore
  into the service drops the cache.
- Filters: `col=value`, `col=op:value` (`eq ne lt lte gt gte like ilike in`),
  `col=is_null`, `col=not_null`. Anything fancier is SQL.
- `query` runs one statement in a read-only transaction: 1 000 rows by
  default (`-n`, at most 100 000), a 10 s timeout (`--timeout`, at most
  60 s), at most 64 MB, cells over 8 KB cut. Results stream as they arrive;
  `--json` prints the API's NDJSON frames (header, rows, then end or error).
- Writes in `query` fail: a statement that isn't a read is refused before
  it runs (exit 2), and a write inside a read (`WITH ... DELETE`, a
  function that writes) fails in the read-only transaction (exit 3).
  Selecting a sensitive column your access masks fails too (exit 3).
  Change data with changesets.
- MySQL and MariaDB: `query` runs reads only (`SELECT`, `WITH`, `SHOW`,
  `DESCRIBE`, `EXPLAIN`, `TABLE`, `VALUES`), never locking reads (`FOR
  UPDATE`, `FOR SHARE`) or executable comments (`/*! */`); named locks a
  query takes are released after it. A table without a primary key or a
  unique `NOT NULL` index pages by offset, up to 10 000 rows; past that,
  use `query`. 64-bit integers and decimals are exact strings, times are
  UTC.

## Redis and Valkey

Dock detects `redis`, `valkey/valkey`, `bitnami/redis`, `bitnami/valkey` and
`redis/redis-stack-server` images, and the Redis template marks its service
itself and sets up access when it starts. The owner is the default user
with `REDIS_PASSWORD` (or the user and password of `REDIS_URL`, whose
`/N` names the logical database); standalone servers only, not cluster
mode.

```sh
dock db keys 'user:*' --type hash      # one page of keys, found with SCAN
dock db key user:1042                  # type, TTL, size and a page of the value
dock db query 'ZRANGE board 0 9 REV WITHSCORES' --db 0
```

- Keys come from `SCAN` steps, never `KEYS`: a page is about 100 keys,
  at most 10 steps or 50 ms, so it may hold fewer and still go on. Sizes
  are `MEMORY USAGE` with 5 samples, an estimate for big values.
- A value comes a page at a time: hash fields and set members by
  `HSCAN`/`SSCAN`, list elements and sorted set members by index, stream
  entries newest first, strings up to 8 KB (`--full`: 1 MB).
- `query` runs one read command (`GET`, `HGETALL`, `ZRANGE`, `XRANGE`,
  `SCAN`, `TYPE`, `TTL`, `INFO`, ...). Commands that read a whole value
  run only up to 10 000 elements (1 MB for strings), else they say what to
  use instead; nothing that writes, blocks, scripts or runs `KEYS`.
- The Data tab's **Keys** view is one grid of keys (type, length,
  sampled size, TTL) filtered by match, type and database, with the open
  key's value on the side; Enter opens it full width, and clicking a part
  of a key's name (`user` in `user:1042`) shows the keys with that prefix.
  **Commands** is the console.
- Key names need level `read`, like rows: they often hold IDs and
  emails.
- Sensitive keys are patterns marked with Data panel `full` (`dock db sensitive set
  --keys 'session:*'`, which replaces the list `dock db sensitive list`
  shows, or Sensitive keys in the Keys view). Callers who
  see sensitive values masked get matching keys by pattern, not name, and
  no console (Redis ACLs can't deny a pattern, so the console could read
  what the list masks); the others read them with an audited reveal
  (`dock db key ... --reveal`).
- Dock's users are ACL users with fixed command lists: `dock_reader`
  reads, `dock_writer` commits changesets, `dock_monitor` reads the
  server's statistics, never keys or `CONFIG`. Redis keeps ACL users in
  memory, so a restart drops them; Dock creates them again as the owner
  on the next use. Browsing never changes eviction order
  (`CLIENT NO-TOUCH`).

## MongoDB

Dock detects `mongo`, `bitnami/mongodb` and
`mongodb/mongodb-community-server` images, and the MongoDB template marks
its service itself and sets up access when it starts. The owner is the
root user (`MONGO_INITDB_ROOT_USERNAME` and `_PASSWORD`, or the user of
`MONGODB_URI`); single servers.

```sh
dock db rows app.orders --where '{status: "open", total: {$gt: 100}}' --order -createdAt
dock db query 'db.orders.aggregate([{$group: {_id: "$status", n: {$sum: 1}}}])'
dock db query 'db.getSiblingDB("analytics").daily.find().sort({day: -1}).limit(7)'
```

- A collection is a table named `database.collection`; its documents'
  top-level fields are the columns (from a sample of 20 documents), and
  `_id` is the key. The **Documents** view is that grid, with the open
  document's fields as a tree on the side; a field a document lacks is
  blank.
- Values are Extended JSON, as typed in the shell: `{status: "open"}`,
  `ObjectId("...")`, `ISODate("2026-11-27T09:14:02Z")`,
  `NumberDecimal("249.00")`. That goes for the filter box (`--where`),
  filters, keys and changes; a bare word is a string. Pages go 10 000
  documents deep at most; past that, use **Query**.
- **Query** runs one read: `find` (with `sort`, `project`, `limit`,
  `skip`), `findOne`, `aggregate`, `countDocuments`,
  `estimatedDocumentCount`, `distinct`, `show dbs` and `show
  collections`. `$out`, `$merge`, `$where`, `$function` and
  `$accumulator` are refused.
- A changeset changes one document: a single server has no transactions.
  An edit matches the document's `_id` and the old values you saw, so a
  document changed since is a conflict and nothing is written.
- Sensitive fields are paths (`customer.email`). MongoDB can't deny a user
  one field, so Dock masks them in pages (`{"$masked": true}` inside a
  document), refuses filters, sorts and changes that touch them, and
  gives callers who see them masked no **Query** while any is marked.
- Dock's users live in `admin`: `dock_reader` (`readAnyDatabase`),
  `dock_writer` (`readWriteAnyDatabase`), `dock_monitor`
  (`clusterMonitor`). Health has the overview and the running operations,
  with Kill.

## libSQL

Dock detects `ghcr.io/tursodatabase/libsql-server` images, and the libSQL
template marks its service itself and sets up access when it starts. The
server has no users: a token is either read-write or read-only, signed
with the server's key. The template keeps that key in
`LIBSQL_SIGNING_KEY` (the server gets its public half in
`SQLD_AUTH_JWT_KEY`), and setup signs two tokens with it: a read-only one
for browsing and **SQL**, which the server itself refuses to write with,
and a read-write one that only commits changesets. A libSQL service
without `LIBSQL_SIGNING_KEY` (one made before the Data panel read libSQL,
or from the image alone) can't be set up: create a new one from the
template and import a dump of the old one (`dock db import`).

- One database, one schema: tables are `main.<name>`.
- Tables with a primary key are editable, by that key; tables without
  one page by rowid and are read-only, and views page 10 000 rows deep at
  most. Changesets run in one transaction and match the old values you
  saw, so a row changed since is a conflict and nothing is written.
- Columns hold what they are given: integers come back as strings (they
  are 64-bit), floats as numbers, blobs as `\x` hex. A value you type is
  a number when it looks like one, except in text columns.
- **SQL** runs one read (`SELECT`, `WITH`, `VALUES`, `EXPLAIN`,
  `PRAGMA`); the server sends a result whole, up to about 10 MB.
- Sensitive columns are masked by Dock, as for MongoDB: a token can't
  deny a column, so callers who see them masked get no **SQL** while any
  is marked. There is no Health tab: the server keeps no statistics.

## ClickHouse

Dock detects `clickhouse/clickhouse-server` and `clickhouse` images, and
the ClickHouse template marks its service itself and sets up access when
it starts. Setup logs in as `CLICKHOUSE_USER`, which needs access
management (`CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1`, as the template
sets), and creates `dock_reader` and `dock_reader_masked`, which can only
read.

- Databases are schemas: tables are `<database>.<table>`, from every
  database but ClickHouse's own, including ones created later.
- Read only: ClickHouse changes rows with mutations, not transactions,
  so there are no changesets. Change data with `clickhouse-client`.
- Pages follow the table's sorting key, 10 000 rows deep at most. Filter
  values are written as ClickHouse reads the column's type
  (`2026-12-17 10:00:00`, `[1,2]`).
- 64-bit integers and decimals come back as strings, so they stay exact;
  arrays, maps and tuples as their JSON text.
- **SQL** runs one read (`SELECT`, `WITH`, `SHOW`, `DESCRIBE`, `EXPLAIN`,
  `EXISTS`), without `FORMAT` or `INTO OUTFILE`. The server stops at the
  row limit and the timeout, and a query's `SETTINGS` can lower them, not
  lift them.
- Callers who see sensitive columns masked read through a user without
  them: name the columns you need instead of `*`. Views and materialized
  views, which could read masked columns, are closed to them, and so are
  `MATERIALIZED` and `ALIAS` columns of tables with a sensitive column.
  There is no Health tab.

## Connecting from your machine

For psql, TablePlus, pg_dump, redis-cli and the like, `dock connect` opens a
port on `127.0.0.1` and carries every connection to the service's private
port through the API. The service never gets a public port. It works for
any service with a port, on any server, and runs until Ctrl-C.

```sh
dock connect db                        # 127.0.0.1:5432, or a free port if that's taken
psql -h 127.0.0.1 -p 5432 -U postgres app
dock connect db --show-url             # also prints postgres://postgres:...@127.0.0.1:5432/app
dock connect cache --port 6380         # pick the local port
dock connect db -e production --confirm production
```

- A tunnel is raw access: no masking, no changesets, and the SQL you run
  isn't in Dock's audit log. So it needs Data panel `full` (or `write` and
  Sensitive columns) in that environment. By default only admins have
  that; grant it with e.g. `dock grant kari@example.com data:full -p shop
  -e staging`.
- API tokens (agents) never open tunnels to production, whatever their
  scope (`write` acts as `propose` there). Use `dock login` for that.
- Production needs `--confirm <environment>`.
- You log in with the database's own credentials. `--show-url` prints the
  connection URL with its password, pointed at the local port, and is
  audited (`data.reveal`). Without it the password isn't shown. For a
  service that isn't one of Dock's databases the URL is one of its
  variables (`DATABASE_URL`, `REDIS_URL` or the one its database
  settings name), so `--show-url` there also needs the permission to
  reveal variables.
- Each connection is audited when it opens (`data.connect`, with your
  address) and closes (`data.disconnect`, with its duration and bytes),
  never its traffic. Access is checked per connection; open ones stay open
  when access changes.
- At most 16 open connections per user or token. Closing either end
  closes the other; there is no idle timeout.
- A reverse proxy in front of the API must pass HTTP upgrades on (Caddy
  and nginx with the usual WebSocket settings do).
