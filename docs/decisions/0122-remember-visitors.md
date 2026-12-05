# 0122: Remember visitors, users and retention

Status: accepted (Saile, 2026-11-29: the whole-page mock v3, Users and
Retention views, Remember visitors off by default)

## Context

A visitor is hash(daily salt, site, IP, user agent) (ADR 0037): the
same person within a UTC day and nobody the next. That keeps Dock
cookieless and makes "visitors" a daily count, but nothing can say who
comes back. The mock Saile picked adds a Users view (the people seen,
with when they were first and last seen and the days they came) and a
Retention view (cohorts of new people and how many returned), both
behind a site setting that is off by default.

## Decision

**A second hash, per UTC year.** With `remember_visitors` on, the
ingest also sets `Person` = hash(yearly salt, site, IP, user agent), in
the same shape as the visitor hash. Everything that counts keeps the
daily `Visitor`, so visitors, sessions and the rollups mean what they
did; only Users and Retention read `Person`. A site with the setting
off sends 0, and so do events from before it was turned on.

**Yearly salts live with the daily ones.** The control plane makes the
salt for this UTC year and the next, seals them in
`analytics_year_salts` (migration 0151) and hands both to every server
with the daily salts (`year_salts` on the wire, no protocol bump: an
older server ignores it and sends no people). Older years' salts are
deleted, so a person can't be followed across 1 January, and an
event's year is its own UTC time's, so servers agree. Yearly salts go
out only with the sites' rules: when the rules can't be read, a server
keeps its old ones but gets no yearly salts, so it never remembers
visitors for a site that may just have turned it off. A server sets the
rules before the salts and keeps no yearly salts when the rules don't
save, or when the salts don't. Yearly salts live in memory only (the
daily ones are kept in a file): each hand-out carries them, the one on
connect included, so a restart can't bring them back beside rules the
control plane has since changed, and until then events get no person
ID while counts go on. A failure to make a yearly salt is logged and
never holds up the daily salts, nor reading them the rules: those go
out without yearly salts.

**The store keeps a `person_id` column** (UBIGINT, default 0), added in
place. `/v1/users` groups the range's events by it (or by `visitor_id`
for a site that doesn't remember, `daily`): the sessions that began in
the range (their entry page views; distinct session IDs when a filter
can leave entries out), page views, and the last place and device, the
most sessions first, at most 200. First seen and its channel are the
person's first event in the raw events kept, whatever the filters, so a
person shows the same first visit in every view. `/v1/user` lists the
UTC days one person was seen on (at most 90). `/v1/retention` puts each
person in the day or week (Monday) of their first event in the raw
events kept, unfiltered; a cohort's size is all of its people, and its
periods count those seen in them, filters narrowing which events count.
At most 16 periods, partial ones at the range's ends included. People
first seen before the range belong to no cohort.

**Without the setting.** Users lists today's daily visitors, and
Retention has no cohorts and says what to turn on. Both read with
analytics read permission, like the dashboard.

**Privacy.** The privacy table lists "Remembered visitors" with the
basics' consent, and the policy text adds a sentence about the yearly
value. Still no cookies and nothing on the device; the hash can't be
reversed without the salt, and the salt is gone after the year.
Turning the setting off stops new yearly hashes but doesn't wipe the
kept ones: they go with their events, after the event retention, and
the guide says so. A policy regenerated after turning it off drops the
sentence, so a site that turns it off keeps the sentence a few days
past its event retention (servers get the change when it reaches them,
and the daily prune removes events after the cutoff).

**Names.** The UI names a person from their hash (adjective, noun and
two hex digits) so a row is easy to talk about; there are no avatars.

## Consequences

- Turning the setting on starts people from that moment; Retention's
  first weeks are small until cohorts fill.
- Two browsers, or a new IP address, are two people, as they are two
  visitors today; a person resets on 1 January.
- Users and Retention read raw events, so they see as far back as the
  site's event retention, which is also how far first seen reaches.
