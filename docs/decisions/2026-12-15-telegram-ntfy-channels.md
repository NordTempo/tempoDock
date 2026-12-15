# Telegram and ntfy alert channels

Status: accepted (decided by the agent, asked for by Saile)

## Context

Alert channels were webhook, Slack (and Mattermost), Discord, Pushover,
email and the phone app. People who run their own servers often get
alerts in a Telegram chat, or self-host ntfy for pushes without an
account anywhere. Both work today only through a webhook relay someone
has to run.

## Decision

Two more channel kinds, grouped like Slack ([0097](0097-outside-heartbeat-and-calmer-alerts.md)):
what queues together goes out as one message listing each alert.

| Topic | `telegram` | `ntfy` |
|---|---|---|
| Settings | The bot's token (from @BotFather) and the chat: a numeric ID (`-100…` for groups and channels) or a public channel's `@name` | The topic's URL (`https://ntfy.sh/<topic>`, or a server of one's own, under a path too) and an optional access token |
| Sealed | Token and chat, in the channel's config, like Pushover's keys | URL and token |
| List shows | `Telegram chat <chat>` | The server's scheme and host; the topic stays sealed, since on a public server it is the only secret |
| Request | `POST api.telegram.org/bot<token>/sendMessage`, `{chat_id, text, disable_notification, link_preview_options}` | JSON publish to the server's root: `{topic, title, message, priority, tags, click}`, `Authorization: Bearer <token>` when set |
| Text | Plain text: headline, message, command, link to the alert. HTML or Markdown would need escaping that clipping can break, and Telegram rejects a message whose markup doesn't parse, which would mark the channel broken | One alert's headline is the title and its message and command the body; a group's title counts them. The alert's link is the click action |
| Urgency | Resolutions and tests arrive without a sound (`disable_notification`) | Open critical alerts priority 4 (high), resolutions 2 (low), the rest 3; emoji tags by the same rule |
| Limits | 4096 characters; one alert's message is clipped to 3000 so it always fits | 4096 bytes, so 1024 characters: a longer message would arrive as an attachment |
| Broken | 401: the bot's token was revoked; any other final 4xx (chat not found, bot removed from the chat): check the chat and the bot | 401 or 403: the token may not write to the topic |
| Reaching private addresses | api.telegram.org is public | The same guard as other channels: an org's ntfy must be public, the platform's may be on the LAN or tailnet (ADR 0020) |

CLI: `--telegram <chat> --telegram-token <token>` and `--ntfy <url>
[--ntfy-token <token>]`, each `-` reading stdin. The UI's Add channel
form gains both kinds. Migration 0157 rebuilds `alert_channels` to widen
its CHECK on `kind`.

## Not now

Telegram forum topics (`message_thread_id`), ntfy with a username and
password instead of a token, ntfy action buttons (resolve from the
notification).

## Performance

Nothing new runs while idle. A delivery is one HTTPS POST, like the
other grouped channels.
