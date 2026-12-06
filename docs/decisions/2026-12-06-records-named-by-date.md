# Records named by date

Status: accepted

## Context

Records took the next free number, so two parallel branches both took
main's highest + 1. A duplicate number is no git conflict, so both could
merge. `scripts/ci/numbering.sh` and `scripts/dev/renumber` caught and
fixed that after the fact, but main could take a number between a
branch's CI run and its merge.

## Decision

A new record is named by date and slug,
`docs/decisions/YYYY-MM-DD-short-topic.md`, titled `# Title` without a
number, and cited as `ADR YYYY-MM-DD-short-topic`. Two branches only
collide by picking the same date and slug, which git reports as a
conflict. Records 0001 to 0124 keep their numbers: code comments cite
them by number. The index lists the numbered records, then the dated
ones by date. `numbering.sh` fails on a new record named by number.

Migrations stay numbered. The store records how far a database got as
`PRAGMA user_version`, a 32-bit high-water mark: a timestamp doesn't fit,
and a high-water mark can't run a migration that merges with an older
timestamp than one a database already ran. Timestamps would need a table
of applied migrations and a way to move every existing database onto it,
for a race `numbering.sh` and `renumber` already handle.

## Consequences

ADRs need no renumbering, so `renumber` and `numbering.sh` only handle
migrations and the node protocol. Ids are longer to cite.
