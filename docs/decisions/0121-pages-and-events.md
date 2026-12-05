# 0121: Pages and events

Status: accepted (Saile, 2026-11-29: the whole-page mock v3, Pages and
Events views)

## Context

The dashboard's Pages panel lists pages by visitors, and its Events tab
counts custom events. The mock Saile picked gives each its own view:
pages with how long visitors stay, where visits end and how fast each
page paints, and events with their trend, change and properties.
`dock.track` sends properties with an event (`props`, a JSON
object of at most 30 values); nothing read them back.

## Decision

**Pages come from raw page views.** `/v1/pages` reads each page view's
next page view in its session (`lead(ts) OVER (PARTITION BY
session_id ORDER BY ts)`) over all of the site's page views in the
range and a day past it, as sessions are read: custom events can keep a
session going past a session gap without a page view, so a range's last
views still find theirs.
Filters narrow the views counted afterwards, so filtering by `/pricing`
doesn't turn every view into an exit. Per page: visitors (approximate,
as filtered dashboards are), views, entries (the `entry` flag), bounces
(entries with no next view), exits (views with no next view) and the
mean time to the next view over the views that had one. A second query
reads the listed pages' visitors per bucket: daily ones from the page
rollups for whole rolled-up days (a day's visitors are its own) and raw
page views for the rest, hourly ones from raw page views. At most 200
pages; the UI asks for 100 (a year's 1M events: about 150 ms).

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

- Pages and events see as far back as the site's event retention; the
  daily totals that outlive raw events have no time on page or
  properties. The views say so when the range reaches past it.
- Time on page can't count a visit's last page (nothing follows it),
  so a page most visits leave from shows the time of the few that went
  on; its exit rate says how few.
