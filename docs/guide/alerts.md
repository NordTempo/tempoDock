# Alerts

An alert opens when something needs someone: a crash loop, a failed
deploy, backup or scheduled job, a failing uptime check or health check,
a domain that stopped working, a new or regressed error, a drop in
traffic, a site that refuses a service's calls or a service that suddenly
makes far more of them ([Outgoing](tracing.md)), an access request. Most resolve themselves once the cause goes away. The
**Inbox** in the menu lists open alerts and the access requests that
wait for an admin ([locked environments](locks.md)). Error alerts (a
new, regressed or spiking error) show only on the
[Errors](watching.md#errors) page, not in the Inbox, its count or on
project pages. Channels don't send them unless a channel opts in: tick
**and errors** on it under Settings › Alerts, or
`dock alerts channel set <name> --errors`. Channels from before this
setting start with it off too, so error alerts no longer notify until a
channel opts in.

Alert channels send them on: a webhook, Slack, Discord, Pushover,
Telegram, ntfy or email, each with a minimum severity, when an alert opens, while it stays
open (`--renotify`) and when it resolves. Admins add them under Settings
› Alerts. Slack, Discord, Pushover, Telegram and ntfy messages link to the alert's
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
`repeated` with the count. A webhook, Slack, Discord, Pushover, Telegram
or ntfy channel waits 10 seconds and sends what arrived together: all but
the webhook get one message listing each alert, a webhook one POST per
notification. Pushover sends critical alerts at high priority, which
gets past quiet hours; ntfy sends them at priority 4 (high), which gets
past Do Not Disturb on Android only once you allow it for ntfy's
high-priority notifications in Android's settings. Telegram and ntfy
deliver resolutions quietly. A Dock that restarts or
updates meanwhile sends what a channel still holds before it stops, once
and without retries. A backed-up channel drops
new alerts past 32 waiting, never a resolution. Email channels aren't
grouped yet: one mail per notification.

```sh
dock alerts                                                      # open ones
dock alerts channel add team --slack https://hooks.slack.com/... # where they go
dock alerts channel add chat --discord https://discord.com/api/webhooks/...
dock alerts channel add phone --pushover <user key> --pushover-token -  # token on stdin
dock alerts channel add tg --telegram -1001234567890 --telegram-token -  # bot token on stdin
dock alerts channel add push --ntfy https://ntfy.sh/acme-dock-alerts   # --ntfy-token - for a protected topic
dock alerts channel set team --errors                                   # send error alerts there too
dock alerts channel add pager --webhook https://hooks.example.com/dock --min-severity critical
dock alerts channel test team
dock alerts resolve 31                                           # by hand
```

## Outside heartbeat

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
