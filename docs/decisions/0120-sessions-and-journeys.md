# 0120: Sessions and journeys

Status: accepted (Saile, 2026-11-29: the whole-page mock v3, Sessions and
Journeys views)

## Context

The analytics dashboard added visits up: visitors, pages, sources. The
mock Saile picked adds two views that show visits as they happened: a
list of sessions, each one opening to what it did, and the paths
sessions took through a site's pages. Dock's twist is what only it
knows: which server answered each page and how long the visitor waited,
and which release served it.

## Decision

**Sessions come from raw events.** The store keeps each event's
`session_id` and `session_start` (a visitor's events with no gap over 30
minutes). `/v1/sessions` groups the events of sessions that began in the
range (and their later events, up to a day past the range) by session,
newest first: start and end, page views, custom events, browser errors
(joined from the errors table), entry and exit pages, source, place,
device, the slowest wait for a first byte and whether a goal was
reached. A filter keeps a session when any of its events matches, so a
session filtered by `/thanks` still counts all its pages. Flags narrow
the list: long (over 30 s), bounced, goal, replay, slow (a first byte of
a second or more) and error. A replay recorded in the session is looked
up in the replay chunks for the sessions listed only. At most 100 a
page, paged back by start.

**One session's events.** `/v1/session` reads a session's page views,
custom events, outbound clicks and errors in order, at most 500, from an
hour before its start to a day after. The API's session ID is the
store's and its start, `ID-START`, so the scan stays bounded without a
second parameter. Core names each page view's server (named for
operators only, as on the map) and its release.

**Journeys are first pages.** `/v1/journeys` takes each session's first
2 to 5 page views in order (`list(path ORDER BY ts)[1:steps]`) and counts
sessions per path, the most common first, at most 200. A path shorter
than the steps means the visitors left there. The UI draws the columns
and flows from those paths (the busiest 8 pages a step, the rest as
Other pages) beside the most common paths, each a link to its sessions
(filtered by entry page) and, for people who may deploy, Save as funnel.

**Permissions.** Both read with analytics read permission, like the
dashboard. Which sessions have a replay (the replay flag and each
session's replay ID) follows replay permission, as the replay list does;
without it the IDs are left out and the flag is refused. Session events
don't include replays; watching one still takes replay permission and is
audited.

## Consequences

- Sessions and journeys see as far back as the site's event retention;
  the daily totals that outlive raw events don't hold sessions.
- Per-visitor detail is now a list anyone with analytics read can page
  through. It holds no more than the events do: no IP, a daily visitor
  hash, the place to the city.
- Server-side requests matched to a session (the mock's "Server side"
  list) are left out: the proxy's access log has no visitor hash to
  match on. The page views' server and wait are what Dock adds.
