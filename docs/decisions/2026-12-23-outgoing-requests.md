# The requests a service makes to other sites

Status: accepted (Saile's pick, mock E "charts follow the host"); builds on [0075](0075-tracing-over-otlp.md) and [0033](0033-traffic-statistics.md)

## Context

Dock showed what reaches a service and nothing about what it calls. A
loop that hammers someone's API was found out from their 429s or their
mail. The question is which sites a service calls, how often, and whether
they started to refuse it.

## Decision

| Topic | Decision |
|---|---|
| Source | The client spans a service's OpenTelemetry SDK already sends its server's trace ingest. They name the host, the path and the answer, inside TLS, with nothing new running on the server |
| Counted when | On arrival, before the sampler and the rate limit, so the counts are of every request reported while 1,750 of 21,000 requests in a test kept a trace |
| Counted what | Client spans with an HTTP method and a host. Not databases, loopback, or names without a dot (services by name). When two libraries trace one request, one span inside the other with the same method, host and path, only the inner one. Calls to the environment's own domains are dropped by the control plane: the Overview draws those |
| Refused, failed | 403 and 429; 5xx and no answer |
| Paths | Every segment that may be an ID, a key or an address becomes `:id`, more readily than for incoming paths: other sites put tokens in theirs. A host or path is masked for readers who can't see secrets where a variable's value appears in it, of any release that served in the 30 days kept. |
| Query strings | Never kept, here or in traces |
| Bounds | 200 hosts by name per service and hour, the rest counted together; 1,000 paths and 1,000 answers. A drain holds at most 200 hosts and 500 paths of a release, 600 and 2,000 of a server and 2,000 releases, which fits one message of the node link; requests of more releases than that, which takes a long outage, are not counted. A read lists the 200 busiest hosts |
| Storage | `outgoing_stats` per host: five-minute points for 24 hours, hours for 30 days. `outgoing_answers` and `outgoing_paths` per hour. `outgoing_traced`: since when a service sends traces, to tell "calls nobody" from "can't see"; a week without any starts it over |
| Who may count | As spans: the token's service must run on the server that sent the counts, and its release be the service's (`releaseSenders`) |
| Transport | `drain-outgoing`, protocol 48, on the minute tick beside `drain-traffic` |
| Calls to a host | Client spans keep `host` and `host_path`, the path as counted; `dock traces --host` lists them |
| Alerts | Every five minutes with counts, one alert a service of each kind, a warning. `outgoing_refused`: a site refused 20 or more requests in 15 minutes, and 5% or more. `outgoing_jump`: 1,000 or more requests in an hour, to a site or in all, and three times the busiest hour of the week that ended a day ago; only for a service that has sent traces for two days. An alert keeps its text until another site joins, so nothing is written while it goes on, and resolves after three quiet hours, so an hourly crawl is one alert. A rise that lasts a day is the new usual. Counts drained after a gap of ten minutes (the server's link was down, or Dock restarted) raise none for an hour: they are of a longer time. One an admin resolved stays away until another site joins or three quiet hours pass, also over a restart within a day. No thresholds to set |
| Reading | `GET …/services/{service}/outgoing`, `dock outgoing` |

Not taken:

- Watching connections on the host (conntrack and TLS names through
  NFLOG) sees services without an SDK, but only names and connections:
  no paths, no answers, and 21,000 requests were 119 connections. It also
  needs a helper with `CAP_NET_ADMIN`.
- OpenTelemetry's HTTP client metrics: Python's leave out the host.
- Limits or blocking. This shows and alerts.

## Consequences

- A service without an SDK shows nothing, and says why.
- An SDK that drops spans under load, or samples them itself
  (`OTEL_TRACES_SAMPLER`), counts low.
- A server on an older protocol counts nothing, and the page says to
  update it.
- Counts that waited while the control plane was away land in the minute
  they arrive, as incoming traffic's do: a gap and then a peak. That peak
  counts as usual for a week, so a jump after a long gap may go unnoticed.
- An SDK that exports each span on its own (`SimpleSpanProcessor`) and
  traces a request with two libraries counts it twice.
- Counts a server handed over that the control plane then fails to store
  are lost, as incoming traffic's are.
- Past 200 hosts, calls to the environment's own domains are among the
  "other hosts": the server doesn't know which those are.
- If an update fails after the new trace store added those columns, the
  store before it can't write to the day's table: spans wait in the spool
  until the update succeeds.
- Requests in flight when an app is killed are lost with its last batch.
