# Platform alerts on the phone, last data and offline

Status: accepted (Saile, 2026-12-09: the platform login offered on one
screen after the org sign-in, from three mocked places; the offline
line as mocked. The rest decided by the agent.)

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
| Last data | The query cache is kept on disk for a day, so the app opens on what it showed last. Accounts in it are written as their keys and linked back from the keychain on restore: no token reaches the disk, and a signed-out account's data is dropped |
| Offline | When no server answers, one line under the title ("Offline · updated 12m ago" in the Inbox) instead of one error per account. While the Inbox refreshes data over a minute old it says "Updated 2h ago". Nothing when all is current |
| Signing out | A server's platform login is signed out with its last organization there |
| Links | dock://alert/<account>/<id> and the other screens' paths open them, with the tabs behind; dock://sign-in?server= fills the server in but never contacts it by itself |
| Device tests | Maestro flows in `mobile/.maestro` for an EAS build, run by hand against a real server |

## Consequences

- An operator approves twice on a new phone; the second approval is a
  code and a tap in the browser they are already signed in to.
- Platform alerts arrive up to 30 seconds late on the phone until a
  platform login can follow events.
