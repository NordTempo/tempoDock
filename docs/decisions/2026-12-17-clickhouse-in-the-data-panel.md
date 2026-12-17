# ClickHouse in the Data panel

Status: accepted (decided by the agent for the coordinator)

Extends [2026-12-16-clickhouse-and-libsql](2026-12-16-clickhouse-and-libsql.md)
("The Data panel") and [0072](0072-mysql-and-redis-in-the-data-panel.md)
(the panel's engines).

## Context

ClickHouse became a database template on 2026-12-16, but the Data panel
didn't read it, so its restore drills could only say "restored and
running". The templates' decision said how it fits: read only, databases
and tables, pages of rows, a console for reads, column grants for masked
readers. This one settles the details.

## Decision

| Topic | Decision |
|---|---|
| Protocol | HTTP (8123), the port the template already exposes, with the login in headers and limits as query settings. Results stream as `JSONCompactEachRowWithNamesAndTypes` lines, read as they arrive; 64-bit integers and decimals come quoted, so they stay exact |
| Owner | `CLICKHOUSE_USER` from the image's variables (the template turns on its access management). Setup checks it may create users and grant |
| Users | `dock_reader` and `dock_reader_masked`, SQL users with `readonly = 2`: they may set a query's settings but never write, and can't set `readonly` back. Constraints on `max_execution_time` and `max_result_rows` (at least 1, at most the panel's caps) keep a console query's `SETTINGS` from lifting the limits the panel sends. No writer or monitor: nothing commits and there is no Health |
| Reader grants | `SELECT ON *.*`, then a partial revoke of `system`, `information_schema` and `INFORMATION_SCHEMA`, so databases created later are readable at once and the query log isn't. Table functions (`url`, `file`, `remote`, `s3`) need grants the reader never gets. It also reads `system.data_skipping_indices` for the schema. Syncing them again revokes nothing, so the reader never goes without |
| Masked grants | Column-level `SELECT` per table on every column but the sensitive ones (and, in a table with any, its `MATERIALIZED` and `ALIAS` columns, which may be computed from them), synced when marks or the schema change, all in one `GRANT ... WITH REPLACE OPTION`. None on views or materialized views, which could read what is masked: masked callers can't page them. `SELECT *` fails for them on a table with a sensitive column, so they name columns |
| Model | Databases are schemas: tables are `<database>.<table>`. Kinds: table, view, materialized view. Columns show their full type (`LowCardinality(Nullable(String))`); `MATERIALIZED` and `ALIAS` columns are generated. The schema shows the primary key, the sorting key when it differs, and skipping indexes |
| Pages | By offset in the requested order, then the sorting key, then every shown column that sorts, 10 000 rows deep: ClickHouse has no unique key to page by, and reads in parallel, so ties need an order of their own. Masked calls leave out the sorting key, which may hold a sensitive column. Filter values are cast to the column's type, so they are written as ClickHouse reads that type; like and ilike match the column's text |
| Read only | No row edits: ClickHouse changes rows with mutations that rewrite parts in the background, not in transactions, so a changeset couldn't match old values or roll back. The Changes tab is hidden and commits are refused |
| Console | One read: `SELECT`, `WITH`, `SHOW`, `DESCRIBE`, `EXPLAIN`, `EXISTS`, without `FORMAT` or `INTO OUTFILE`, with the service's database (`CLICKHOUSE_DB`) as the current one. The panel's own reads name every table in full and don't need it. The server enforces the row cap (`max_result_rows` with `break`) and the timeout (`max_execution_time`); stopping early closes the request, which cancels the query on the server |
| Health | None in the panel for now: the Health tab is hidden |
| Drills | Count tables through the panel, like the other engines. With ClickHouse covered, every database template does, and the "restored and running" fallback is gone |

## Consequences

- ClickHouse services made before this get the panel by running setup
  (the template's next release does it itself).
- A masked caller's `SELECT *` fails on a table with a sensitive column,
  as it does on Postgres and MySQL, whose masked readers have column
  grants too.
