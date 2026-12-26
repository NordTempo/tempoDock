# 0121: Pages and events

Status: accepted (Saile, 2026-11-29: the whole-page mock v3, Pages and
Events views), amended 2026-12-26 (pages without filters read the daily
rollups)

## Context

The dashboard's Pages panel lists pages by visitors, and its Events tab
counts custom events. The mock Saile picked gives each its own view:
pages with how long visitors stay, where visits end and how fast each
page paints, and events with their trend, change and properties.
`dock.track` sends properties with an event (`props`, a JSON
object of at most 30 values); nothing read them back.

## Decision

**Pages without filters come from the daily rollups** (0037), as the
dashboard's do: a page's visitors, views, entries and exits are the
`page`, `entry_page` and `exit_page` rows a day already has. One more
dimension of the store's own, `page_next`, holds what they lack: the
page's bounces, and the time from its views to their sessions' next ones,
in units of 100 ms. Days are UTC days. A visitor's ID, and so its
session, ends with one, which makes days add up: a month's visitors of a
page are the sum of its days' visitors, so someone who comes back on
another day counts again, as everywhere in Dock Analytics.

The range's edges, today, days that got events after they were rolled up
and everything filtered are read from raw page views: `/v1/pages` reads
each one's next in its session (`lead(ts) OVER (PARTITION BY session_id
ORDER BY ts)`) over all of the site's page views there and a day past
them, as sessions are read. Filters narrow the views counted afterwards,
so filtering by `/pricing` doesn't turn every view into an exit. Per
page: visitors, views, entries (the `entry` flag), bounces (entries with
no next view), exits (views with no next view) and the mean time to the
next view over the views that had one. A second query reads the listed
pages' visitors per bucket, days from the rollups and hours from raw page
views. At most 200 pages; the UI asks for 100.

Days rolled up before `page_next` existed get it on the store's next
start, from their raw events, a day per transaction beside the ingest
(5 s for a year of 17M events); until then pages are read raw. A day is
filled only while all its page views are still there. One that lost some
to retention or the size limit first stays out of the pages, with the
days before it. An older store drops
the rows of a day it rebuilds, so an upgrade after a downgrade finds and
fills that day again. Rollups outlive raw events, so the control plane
asks for no more than the site's event retention.

Visitors are exact without filters. Until this amendment they were
DuckDB's `approx_count_distinct`, which is about 10% off per page (13%
standard deviation, up to 44% on a seeded month), often more than the
page's views, and disagreed with the dashboard's own Pages panel. With
filters they still are.

**LCP per page comes with the pages.** The same request reads the
listed pages' LCP at p75 from the vitals table, as the Vitals view's
page breakdown does. A filter on a dimension Web Vitals don't keep
(referrer, channel, UTM) leaves LCP out rather than the pages.

**Events count raw custom events.** `/v1/events` counts each event name
and its visitors, with counts per bucket, at most 200. A page filter
keeps the events sent on that page (elsewhere it means page views).
Core then reads the same names in the range of the same length just
before (without series) for each event's change, whatever their rank
was then; when that read fails, or that range starts past the site's
event retention, the change is unknown (`compared` false), not "new". Compare's year and none options are the dashboard's
only.

**Properties are read from the JSON.** `/v1/event-props` takes one
event, unnests `json_keys(props)` and counts each key's values read as
text (`json_extract_string` with the key quoted, so keys with dots or
quotes still match), the most frequent first, at most 200 rows. The UI
shows a tab per key.

**Page titles are left out.** The script doesn't send them; adding them
would grow every page view for a column the path already names.

**Permissions.** Both read with analytics read permission, like the
dashboard.

## Consequences

- Pages and events see as far back as the site's event retention. The
  views say so when the range reaches past it.
- A page's row more per page and day in the rollups: 0.7% of the database
  on a site with 2,000 pages, 7% where nearly every visit has a path of
  its own.
- Time on page can't count a visit's last page (nothing follows it),
  so a page most visits leave from shows the time of the few that went
  on; its exit rate says how few.
