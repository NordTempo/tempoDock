# Database health

The Data page's **Health** view shows it: an overview with what needs a
look, then the queries, sessions, tables and indexes, each with details on
the side. It reads when you open it and when you press R; Follow on
Sessions refreshes every 5 seconds while the page is visible, for up to
10 minutes. "Explain in SQL" opens a statement's generic plan in the SQL
tab. The same from the terminal:

```sh
dock db health                    # connections, cache, size, and what needs a look
dock db queries --order mean      # slowest statements (pg_stat_statements)
dock db sessions                  # running, idle in a transaction, waiting, and who blocks
dock db storage --indexes         # sizes, scans, dead rows, unused and duplicate indexes
```

Dock reads the database's own statistics when you ask, as `dock_monitor`, a
role that is a member of `pg_monitor` and can't read table data. Nothing is
stored and nothing runs while nobody looks. Every read has a 2 second
timeout and skips the exact size of a table someone holds an exclusive lock
on, so it never waits in that lock's queue. Counters count since their last
reset or the server's start.

The overview, tables and indexes need level `schema`; queries and sessions
show statement texts and need `read`, with values redacted when your access
masks sensitive columns (texts that mention a password are redacted for
everyone). Looking at texts is audited as `data.insights`, like browsing.
Hints come with a statement to copy (`DROP INDEX CONCURRENTLY ...`,
`VACUUM (ANALYZE) ...`): put it in a migration or run it yourself; Dock never
does.

The queries view needs `pg_stat_statements`. New Postgres template
databases have it on. For one created before, "Turn on query stats" in the
Queries view (`dock db queries enable`) stages the start command change; it
goes live with your next deploy, which restarts the database for a few
seconds, and Dock creates the extension then. Dock never applies it on its
own. Other Postgres services need `-c shared_preload_libraries=pg_stat_statements`
in their start command, then someone with Data panel `full` creates the
extension the same way.
Without `pg_monitor` (some managed services refuse the grant) the monitor
still reads sizes and counts, but not other roles' statement texts; the
views say so.

On MySQL and MariaDB the monitor is a user with `PROCESS` and read access
to `performance_schema` (and `mysql.innodb_index_stats`, for index sizes),
created on first use like on Postgres. Queries are the server's statement
digests, whose text already has `?` for every value; they aren't per user,
so Dock's own statements show too. Tables and indexes count rows read by
full scans and through each index since the server started. MariaDB ships
with `performance_schema` off: add `--performance-schema=ON` to the start
command and deploy to get the queries view and index use (sessions, sizes
and the overview work without it). Cancel query is `KILL QUERY`, End
session `KILL CONNECTION`.

Redis and Valkey have Overview, Commands, Clients and Keys. The overview
is `INFO`: memory against `maxmemory` and what happens at the limit,
evicted keys, hit rate, commands per second and keys. Commands are `INFO
commandstats` (calls and time per command, never arguments), with each
command's slowest call from the slow log; Redis always counts them. Clients
are `CLIENT LIST`: a client in a `MULTI` shows as idle in a transaction, one
blocked in `BLPOP` and the like as waiting. Keys groups a sample of each
database's keys (about 1,000 in all, sized with `MEMORY USAGE`) by prefix
(`user:`), scaled to the key count, with the biggest key of each; it needs
level `read`, like browsing (`dock db storage --keys`). Hints flag memory
near the limit, evicted keys, failing snapshots or append-only writes, and
sampled keys over 16 MB. Redis can't stop a running command, so there is no
Cancel; End client is `CLIENT KILL`. Reset is `CONFIG RESETSTAT` and
`SLOWLOG RESET`; Redis keeps no time for it, so there is no "counting
since".

From a session's side pane, "Cancel query" stops its running statement
(the app gets an error, its connection stays) and "End session" drops its
connection and rolls back its open transaction, the usual fix for a
session idle in a transaction that blocks others. Both need level `write`,
so by default only admins can on production, and tokens never can there;
ending a session on production asks for the environment's name. They run
as the database owner, are audited as `data.cancel` and `data.terminate`,
and only hit the query you saw: a session that moved on is left alone.
Data panel `full` resets the query stats (`dock db queries reset`).
