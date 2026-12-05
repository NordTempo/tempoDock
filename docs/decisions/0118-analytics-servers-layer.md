# 0118: The map's Servers layer

Status: accepted (Saile, 2026-11-29: the whole-page mock v3, the globe
opens on Servers; Saile, 2026-12-05: it opens on Visitors, Servers is
the third tab)

## Context

The whole-page mock Saile picked opens the Globe view on a Servers
layer: a line from each city to the Dock server that answered it,
coloured by how fast, a list of the servers with their visitors and
speed, the slowest places, and a nudge to add a server where visitors
wait. Events didn't say which server answered or how long a page took.

## Decision

**The browser measures the wait.** A page load's first page view carries
`f`, the milliseconds until the page's first byte (navigation timing's
`responseStart`, from activation for a prerendered page), which the
ingest keeps as `Event.FirstByte` up to 60 s. It is what the visitor
waited: the network to the server and the server's answer. Route
changes in a single-page app carry nothing.

**The spool says which server.** The control plane forwards each
server's spool to the store under the source `server:<id>`
(`analytics.ServerSource`); the store stamps every event it writes with
that server (`Event.Server`, `analytics.AnsweredBy`), never one a writer
sends. The bench's seed is the one exception: it has no spool, so its
events say their own server; any other source's events get none. Both are new
`events` columns, `server_id` and `first_byte`, added on start with 0
for earlier events. The server is the one whose Caddy took the request,
the one the visitor's connection reached.

**Raw events, approximate numbers.** The store's `Servers` groups a
range's page views by server and city (grouping sets give each server's
totals in the same scan): visitors by `approx_count_distinct` and the
median wait by `approx_quantile`, so a year of a busy site stays within
the store's memory. It reads raw events as filtered queries do: 157 ms
over a year of 1M events on the perf machine, inside the 200 ms budget
`make perf` now holds the map's queries to.

**Servers are placed by their public address.** The control plane asks
the store's location database (`/v1/locate`) where each server's public
addresses are, only for the servers that answered the site, and keeps
an address it placed while a server has it; one it couldn't place is
asked again next time, since the store may not have loaded its location
database yet. A server without one (behind a
tunnel) has no place and draws no lines; it is still listed.

**Names stay with operators.** As elsewhere, an organization doesn't see
the platform's servers by name (ADR 0027): others see "the control
plane" or "another server", with its city.

**The view.** Servers is the Globe's first mode. Cities are dots
coloured by their median wait: green under 200 ms, amber to 500 ms, red
over; lines to their servers in the same colours, the busiest on top;
servers are white squares. The list beside it has the servers, the five
slowest places with at least 2% of the visitors, and, when one with 5%
waits over 500 ms, a line saying a server nearer them would cut it, with
a link to the console's servers for operators. It doesn't promise a
number: Dock can't know what a server there would answer in.

## Consequences

- Visits counted before this have no server or wait: the layer fills in
  as page loads arrive.
- These are the first columns added to `events`, so a store binary older
  than this can't append to a database this one opened. Dock doesn't
  downgrade (ADR 0028), but a failed update's rollback could run the old
  store on it: its writes then fail and events wait in each server's
  spool (256 MB each) until the next update starts this store again.
- The script grows by one field on the first page view (1.3 KB gzipped).
- A server's place is where its address's network is registered, which
  for some hosting providers is their head office, not the data centre.
