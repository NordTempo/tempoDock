# A refused point-in-time restore turn changes nothing

Status: accepted (decided by the agent, direction agreed with Saile)

## Context

Turning point-in-time restore on or off restarts the database with or
without the archive settings ([0093](0093-point-in-time-restore.md)).
The turn was recorded first (the row, the archiver, and the daemon's
mark that new containers archive), then the restart release was asked
for. When the release was refused, most often because another release of
the database was still deploying, a turn-off was put back but a turn-on
was not.

Turning it on while the restart that turns it off was still deploying
showed it: the turn-on answered "release 3 is already deploying", and
the Backups page then said point-in-time restore was on, with an
archiver running, while the restart that went live ran Postgres without
archiving. Its first base backup came from that container, so the window
offered times nothing had archived.

## Decision

| Topic | Decision |
|---|---|
| While a release deploys | Turning on or off is refused with "already deploying" before anything changes, as a deploy is |
| When the mark flips | The mark that new containers archive (or don't) flips once the restart release exists and before it deploys: from then on no other release can start the database's container, so the restart's container is the first to start with it |
| A restart that can't start | Whatever the reason (a release that started a moment earlier, a suspended org), the row is put back as it was stored (or removed when there was none) and, for a turn-on, the archiver is removed, or started again with the archive it had while a turn-off still finishes. The mark never flipped |
| Unchanged | A stopped or sleeping database turns at once and restarts nothing; a restart that fails once it deploys is settled as before (0093, "A turn-off whose restart fails") |

## Consequences

- A refused turn leaves the Backups page, the row, the archiver and
  Postgres as they were.
- Turning on or off while a deploy runs is refused until it is done, as
  another deploy is; nothing needs undoing afterwards.
