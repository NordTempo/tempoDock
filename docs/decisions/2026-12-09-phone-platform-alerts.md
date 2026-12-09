# Platform alerts on the phone

Status: accepted (decided by the agent; Saile's pick of where the app
offers it pending, built as the agent's pick A)

## Context

The phone app signs in with an org login (`cli: phone`), which by
[0080](0080-permissions-roles-groups-and-agents.md) never runs the platform, so an operator saw
only their organization's alerts. The app couldn't even tell whether
the person had a platform role: an org login's `/me` didn't say. Its
"Recently resolved" list was today's resolved alerts among the newest
100, because the alert list pages by ID. And a keychain that couldn't
be read left a blank screen.

## Decision

| Topic | Decision |
|---|---|
| Credential | The phone takes a platform login the way `dock login --platform` does: a second browser approval (`/auth/cli` with `platform`). An org login still never reads the platform; no new kind of token |
| Who is offered it | `/me` gains `user_platform`, the platform role of the person an org login acts for. After the org sign-in, someone with one sees "Add platform alerts" or "Not now" |
| Where it lives | One platform login per server in the keychain, beside the org accounts, listed in You with Sign out |
| Inbox | Platform alerts join the same groups (Users affected, Nobody affected), labelled "platform". A platform login has no event stream (it acts in no org), so its alerts refetch every 30 seconds while the app is open |
| Resolved today | `GET /alerts?resolved_since=<time>` lists the alerts resolved since then, newest first and paged by ID like `all`. The app asks from local midnight and pages to the end: every alert resolved today |
| Keychain | When the keychain can't be read the tabs give way to "Can't read your sign-ins" with Try again, instead of the sign-in screen |

## Consequences

- An operator approves twice on a new phone; the second approval is a
  code and a tap in the browser they are already signed in to.
- Platform alerts arrive up to 30 seconds late on the phone until a
  platform login can follow events.
