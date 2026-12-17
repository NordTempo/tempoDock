# Analytics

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
minute, when its address loaded no page from Dock's proxy before it (a
beacon posted directly; hostnames whose pages Dock doesn't serve, pages
from the browser's cache and beacons from Cloudflare's edge addresses
aren't checked), when it shows a sign of automation and nobody pressed,
typed, touched or moved the pointer before leaving within 5 s, or when
weaker signs add up, such as a headless window, a test screen size,
Chrome without its own globals or plugins, WebGL drawn in software, no
browser languages, a Chrome user agent from a browser that isn't
Chrome, or a Chrome over a year old. Hits from scanner networks are
left out too, and hits from hosting providers' networks (about 9,700 of
them) that also look automated or were left without any interaction;
someone on a VPN still counts. Left-out page loads are only counted, per
day. A site's **Bots** view shows each bot's requests at Dock's proxy,
crawlers that never run the script included, grouped by what they do
(AI training, AI search, search, link previews, monitoring), and what
was left out of visits and why. Visits from AI assistants' answers
count as their own channel, `ai`.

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
