# Watching

What Dock shows about running services, and where it sends word when
something breaks. Requests, traces and metrics have their own page,
[Tracing](tracing.md); status pages theirs, [Status pages](status-pages.md).

## Logs

A service's **Logs** tab follows its output live: stdout and stderr, with
error lines marked. Pick a release to read an older one: when Dock
replaces or removes a container it keeps its log, up to 64 MB per
service (compressed) and 30 days.

```sh
dock logs -s web --follow                  # live, on to each new release
dock logs -s web --grep timeout --since 1h # search
dock logs -s web --release 41              # a release that no longer runs
dock logs -s web --build                   # the newest build's log
```

A **log drain** sends every service's output in an environment somewhere
else as it is written: `http` (JSON lines), `syslog` or `loki`. Admins
add them in the project's Settings, or with `dock logs drain add` (see
[log drains](deploying.md#log-drains)). A slow drain never holds an app
up: its lines are dropped and counted instead.

## Errors

**Errors** (the organization's view, and each service's tab) groups
errors from three places into issues:

| Source | Counted |
|---|---|
| Logs | A line with an error level, a panic or a stack trace; one error each, however many lines |
| Browsers | The site's JavaScript errors, from [Analytics](#analytics) on the service's domain |
| Traffic | A minute in which at least 5 requests, and 5% of them, answered 5xx |

Errors that differ only in numbers, IDs or line numbers are one issue,
so an issue survives a deploy. An issue is **new** in its first release
or day, **regressed** when it comes back after being resolved, and
**resolved** by a person or by itself after 7 days without an error.
A deploy that fails opens issues for the errors its app logged, like a
live release. Two things are left out: lines about Dock's own health
check getting a 404, and what the app wrote while Dock stopped it.
`dock diagnose` shows the failed deploy's output with the likely cause;
in the UI the service's Overview says it under its status, with the
environment where the same image runs, the settings that differ, and the
fix that fits (for a port, "Use staging's port 8080" saves it and deploys
the image again).

```sh
dock errors                     # the organization's open issues
dock errors -p shop -s web      # one service's
dock errors show 12             # where, how often, since which release, a sample
dock errors resolve 12          # seen again, it regresses and alerts
```

## Alerts

An alert opens when something needs someone: a crash loop, a failed
deploy, backup or scheduled job, a failing uptime check or health check,
a domain that stopped working, a new or regressed error, a drop in
traffic, an access request. Most resolve themselves once the cause goes away. The
**Inbox** in the top bar lists open alerts and the access requests that
wait for an admin ([locked environments](agents.md#locked-environments-and-access-requests)).

Alert channels send them on: a webhook, Slack, Discord, Pushover or
email, each with a minimum severity, when an alert opens, while it stays
open (`--renotify`) and when it resolves. Admins add them under Settings
› Alerts. Slack, Discord and Pushover messages link to the alert's
release or service in the UI once Dock has a public address or
`[hooks] ui_url`. A delivery that fails is retried
for about 20 minutes, waiting longer when Slack asks (`Retry-After`); an
answer that can't change, like Slack's 404 for a removed webhook, isn't
retried and marks the channel broken: its error says what Slack said,
and an alert stays open until a test or a delivery works again, or the
channel is removed. Alerts are kept calm: an
unhealthy, uptime down, crash loop or server offline alert resolves only
once its condition has stayed clear for `[alerts] settle_minutes`
(3 by default), so a service that flaps sends one message when it opens
and one when it has been quiet, saying how many times it happened. A
deploy or backup that fails again while its alert is open sends
`repeated` with the count. A webhook, Slack, Discord or Pushover channel
waits 10 seconds and sends what arrived together: Slack, Discord and
Pushover get one message listing each alert, a webhook one POST per
notification. Pushover sends critical alerts at high priority, which
gets past quiet hours. A Dock that restarts or
updates meanwhile sends what a channel still holds before it stops, once
and without retries. A backed-up channel drops
new alerts past 32 waiting, never a resolution. Email channels aren't
grouped yet: one mail per notification.

```sh
dock alerts                                                      # open ones
dock alerts channel add team --slack https://hooks.slack.com/... # where they go
dock alerts channel add chat --discord https://discord.com/api/webhooks/...
dock alerts channel add phone --pushover <user key> --pushover-token -  # token on stdin
dock alerts channel add pager --webhook https://hooks.example.com/dock --min-severity critical
dock alerts channel test team
dock alerts resolve 31                                           # by hand
```

### Outside heartbeat

Every alert is sent by the control plane, so the one failure that takes
the control plane down sends nothing. The heartbeat covers it: while the
control plane runs, it sends a GET to one URL every few minutes. Point it
at a dead man's switch, a monitor outside this server that raises the
alarm when the pings stop. Any service or endpoint that expects a
regular GET works.

```sh
dock alerts heartbeat set https://monitor.example.com/ping/3f2a   # every 5 minutes
dock alerts heartbeat set - --every 2 < heartbeat-url             # the URL from stdin
dock alerts heartbeat                                             # how the last pings went
dock alerts heartbeat test                                        # send one now
dock alerts heartbeat remove
```

Operators set it. The URL names the check, so it is stored encrypted and
only its scheme and host are shown. Set the monitor's grace period to a
few intervals: a ping that fails isn't retried, the next interval is the
retry, and a control plane restart skips at most one. The address may be
private (a monitor on your own network); redirects aren't followed.
Three failed pings in a row open a platform alert, which resolves with
the next ping that works. A control plane whose database is stuck stops
pinging too.

A server other than the control plane can't send alerts itself. When it
has lost the control plane for five minutes it says so once in its log
(`journalctl -u dock`), at error level, and once more when the link is
back, with how long it was gone. Its apps keep running meanwhile. A
server that dies is what the server offline alert is for.

## Analytics

Dock Analytics counts visits to your sites first party and without
cookies: nothing is stored in the visitor's browser. A visitor is a hash
of a salt that changes daily, the site, their address and browser, so one
person counts once a day and nothing names them. A site also gets browser
errors, Web Vitals, goals, funnels and, where turned on, session replays
of a sampled share of page loads.

**Dates.** The range above a site's views opens on named ranges (keys
T, Y, W, M and A pick today, yesterday, 7 days, 30 days and all time),
ranges from the service's latest releases and its latest outage, and two
months to pick days on, marked where a release went live or the service
was down. ‹ and › step by the range's length. The numbers compare with
the range before it, the same days a year before, or nothing.

```sh
dock analytics stats shop --range 7d --compare year
```

**Replays** load the page's own images and fonts through Dock, from the
site's hostnames, as they are now. Images and fonts from other hosts
don't show, nor do ones that redirect, are over 8 MB, or sit behind
Dock's login protection (the site answers with its login page).

**Consent.** Session replay needs the visitor's consent, so by default it
waits for it: a page records only once your consent banner calls
`dock.consent(true)`. Most sites run the rest without a banner, but
Norwegian law has no explicit exemption for statistics; `--consent all`
holds everything back until consent, and `--consent none` runs
everything at load (for sites that add the script only after consent). A
site's settings page shows what each setting means under Privacy, with
privacy-policy text to copy. This is not legal advice.

```html
<script>
  // in your consent banner's callbacks
  dock.consent(true);  // accepted
  dock.consent(false); // declined or withdrawn: replay stops
</script>
```

An operator picks the server the analytics store runs on first
(`dock analytics server`). Then a service counts its visits: every
verified domain of it that doesn't redirect, including ones added later,
counts for its site, named after its custom domain (or the service, with
none; `dock analytics sites` lists them). Dock adds the script tag to the
site's pages itself, so the app needs no change; a page that should load
it itself (or not at all) can, with `dock analytics site set shop
--auto-script off`. One service's domains are told
apart inside the site with the Domains breakdown or a `hostname` filter.
Below, web's site is `shop`.

```sh
dock analytics enable -s web             # count web's visits
dock analytics move shop --to web-v2     # hand the site and its history to a new service
dock analytics stats shop                # visitors, pages, sources
dock analytics errors shop               # browser errors, grouped
dock analytics vitals shop               # LCP, INP, CLS at p75
dock analytics replays shop              # sessions, with --errors for the ones that failed
dock analytics sessions shop --only goal # visits one by one; give one's ID for its events
dock analytics journeys shop --steps 3   # the paths visitors took through the pages
dock analytics pages shop                # time on each page, bounces, exits, LCP
dock analytics events shop signup        # custom events, or one event's properties
dock analytics users shop                # the people who came, the most sessions first
dock analytics retention shop            # how many of each week's new visitors came back
dock analytics goals add shop signup page:/welcome
dock analytics funnels add shop checkout page:/cart page:/pay page:/done
dock analytics site set shop --replay on # a site's own settings
dock analytics site set shop --consent all # nothing before consent
```

**Bots.** Visits only count people. A page load is left out when its
user agent is a bot's (about 150 named ones, and isbot's patterns for
the rest), when the browser says it is automated, when it lacks headers
every browser sends, when one address loads more than 120 pages a
minute, or when weaker signs add up, such as a headless window, a test
screen size, Chrome without its own globals or plugins, or a Chrome over
a year old. Hits from scanner networks are left out too, and hits from
hosting providers' networks (about 9,700 of them) that also look
automated; someone on a VPN still counts. Left-out page loads are only counted, per
day. A site's **Bots** view shows each bot's requests at Dock's proxy,
crawlers that never run the script included, grouped by what they do (AI
training, AI search, search, link previews, monitoring), and what was
left out of visits and why. Visits from AI assistants' answers count as
their own channel, `ai`.

**Crawler rules.** The Bots view's **At the proxy** list allows, slows
or blocks bots by what they do (AI training, AI search, search, SEO...)
or by company, before a request reaches the site: a blocked bot gets a
403 (its `/robots.txt` is still served) and a slowed one 60 requests a
minute per server, then a 429. A company's rule wins over its kind's.
A blocked bot's other requests never wake a sleeping environment or
reach a login page; its `/robots.txt` goes through like anyone's.
The view counts the requests refused and slowed, and the bandwidth that
saved. From the CLI, `dock analytics site set shop.example.com --crawler
ai-training=block --crawler OpenAI=allow`; `dock analytics defaults set`
sets them for every site.

**Downloads.** A file fetched with `curl` or `wget` runs no script, so
a site can name paths whose requests count anyway: `dock analytics site
set shop --download /install.sh --download '/releases/*'`, or
**Downloads** in its settings. Dock's proxy counts each served `GET` of
one as a `download` event, with the file and the client (`curl`,
`Wget`, `browser`...) as its properties, and the visitor and country
counted as for a page view. Crawlers and scanners are left out, and the
site's ignored addresses and excluded paths apply. They are in the
**Events** view, and `dock analytics events shop download` lists them.
Nothing runs on the visitor's device, so nothing waits for consent.

**Releases.** At the bottom of the Overview, the newest releases of the
site's service each get the time since they went live against as long
a time before, up to a week each side, with a verdict (**Show all**
lists the rest). Bounce rate and the share of visitors reaching a goal
count when they changed past chance and by enough to matter; how fast
pages paint (LCP) counts when it moved by a fifth and at least 200 ms,
with 30 samples each side; visitors are shown but not judged. Traffic
moves for many reasons besides a release, so a verdict is a hint, not
a cause. The chart shades the times the service's uptime checks saw it
down.
Under Visitors, **+ about N the script missed** estimates the visitors
the script didn't count (blocked, or gone before it ran), from the
pages Dock's proxy saw browsers load in the last 30 days.

```sh
dock analytics releases shop             # what each release did to visits
```

**Sessions and journeys.** **Sessions** lists a site's visits one by
one, newest first: where from, the pages they entered and left on, how
long they stayed. Flags narrow the list to visits that stayed over 30
seconds, bounced, reached a goal, have a replay, waited a second or more
for a page, or hit a browser error. Opening one shows what it did in
order, each page with the server that answered it, how long it waited
and the release that served it. **Journeys** draws the paths visits
took through the first 2 to 5 pages (a page opened again right after
itself, such as a reload, is one step), with the most common paths
beside it; each opens its sessions or becomes a funnel.

**Pages and events.** **Pages** lists each page with its visitors over
the range, views, the mean time until the visit's next page, its bounce
rate (visits that began there and saw nothing else), its exit rate (the
share of its views that ended a visit) and how fast it paints (LCP at
p75). **Events** lists the custom events pages send with
`dock.track("signup", { plan: "pro" })`, each with its count over the
range and its change against the range before; pick one to count each
value of each of its properties. Both read single events, so they see
as far back as the site's event retention.

**Users and retention.** By default a visitor is a hash that changes
every day, so nobody is the same person tomorrow. Turn on **Remember
visitors** in a site's settings (`--remember-visitors on`) and the hash
lasts the calendar year instead: still no cookies and nothing stored in
the browser, and it starts over on 1 January. Counts don't change; a
visitor still counts once a day. **Users** then lists the people seen in
the range, the most sessions first, each with a name made from the hash,
when they were first and last seen, and the days they came in the last
five weeks. **Retention** groups people by the day or week they were
first seen and shows the share of each group seen again in each one
after. People count from when the setting was turned on. Without it,
Users lists today's visitors and Retention is empty. The privacy policy
text mentions it while it is on. Turning it off stops new yearly hashes
once every server has the change; the ones already kept go with their
events, at the daily prune after the event retention, so keep the
policy's sentence a few days past that.

**Globe.** A site's **Globe** view puts its visitors on a globe or a
flat map. In **Visitors** each city is a dot sized by its visitors, in
**Areas** countries are shaded by theirs. **Servers** draws a line from
each city to the server that answered it, coloured by how long its pages
waited for their first byte (green under 200 ms, amber to 500 ms, red
over), and lists your servers and the slowest places. Zoom in (scroll,
double-click or +) and each country in view is drawn by its regions
(states, counties, provinces), shaded by the visitors of the cities in
them. Clicking a city filters the site by it; the list beside the map
does the same. Cities are placed with the location database; a country
none of whose cities it can place shows as one dot at its middle, for
all its visitors.

The top bar's **Analytics** has every site; a service's Requests tab
shows its own site's visitors.

## Images

Dock scans the image of every live release for known vulnerabilities,
after it went live and only while no build or deploy runs, so a scan
never slows a deploy. **Images** lists them worst first; an image's page
groups what it found by fix: rebuild on a newer base image, upgrade the
app's dependencies, or no fix yet. An image deployed by tag, like a
database template's, is checked daily for a newer image of its tag, which
**Update** deploys: on the service, on the image's page (with **Check
now** to ask at once) or for every image at once with **Update all**.
With automatic image updates on (`dock image-updates auto`), a service
updates itself after the daily check, a snapshot of its volumes first.

```sh
dock images                       # every live image, worst first
dock vulns -s web                 # one service's
dock vulns --fixable              # only what a fix exists for
dock vulns ignore CVE-2026-1234 --reason "not reachable" --days 30
dock image-updates auto -s db     # update to the tag's newer image on its own
dock alerts vulns critical        # alert when a live image has a critical one
```
