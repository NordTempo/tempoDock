# A point-in-time restore turn-on that fails early stays off

Status: accepted (decided by the agent, direction agreed with Saile)

## Context

Turning point-in-time restore on restarts the database with the archive
settings ([0093](0093-point-in-time-restore.md)). The turn is recorded
once the restart release exists: the row says on, the archiver runs and
the daemon's mark says new containers archive
([2026-12-18-a-refused-pitr-turn-changes-nothing](2026-12-18-a-refused-pitr-turn-changes-nothing.md)).

A database is replaced, never run side by side: the restart stops the
old container, then starts the new one. A restart that failed before
the old container stopped, on an image or a volume step or because the
old container wouldn't stop, left that container running without the
archive settings. Point-in-time restore still read as on, with an
archiver nobody wrote to, and a backups move, or the same move after a
daemon restart, took the new archive's first base backup from that
container. The window it offered times nothing had archived.

A turn-off whose restart fails is already settled by whether the old
container stopped (0093, "A turn-off whose restart fails"). A turn-on
wasn't.

## Decision

| Topic | Decision |
|---|---|
| It fails before the old container stopped | The turn-on is undone before the failed deploy leaves the old release running: the row is put back as it was stored before the turn-on (off, or none), the archiver is removed and the mark says off. Nothing ever archived, so nothing is lost. The audit log says point-in-time restore stays off and why |
| It fails after the old container stopped | The turn-on stands: the failed deploy brings the old release back in a new container, built with the archive settings, so it archives. Its archive's first base backup is taken then |
| While the environment moves | Turning on or off is refused before anything changes, as it is while a release deploys. A move starts the old release on the target with the settings the mark says, while the restart that turns it waits for the move: the old container would then archive, and undoing the turn would leave it archiving to nobody |
| Unchanged | A restart that can't start changes nothing (2026-12-18-a-refused-pitr-turn-changes-nothing); a turn-off whose restart fails is settled as before (0093) |

## Consequences

- After a failed turn-on, the Backups page, the row, the archiver and
  Postgres agree: on with a container that archives, or off.
- A daemon restart finds what the failed turn-on left on disk, so it
  can't turn a half-done turn-on back on.
- A turn-on interrupted by a daemon shutdown mid-restart is not
  covered: its release fails on the next start without this step.
