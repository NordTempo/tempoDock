# Phone push

Status: accepted (decided by the agent; ADR 2026-12-09-phone-app named
the channel kind and Expo's push service)

## Context

The phone app shows alerts while it is open. The two moments it exists
for, an agent waiting and something breaking, happen while it is closed,
so it has to push. A push leaves Dock through Expo's push service and
then Apple's or Google's, and shows on a lock screen, so it must carry
nothing a person couldn't read over someone's shoulder. Every push opens
the exact screen it is about.

## Decision

| Topic | Decision |
|---|---|
| Channel | A `phone` alert channel kind, an organization's only (the app doesn't sign in to the platform). It has no settings: it pushes to every phone registered in the org, with the usual minimum severity, reminders and grouping |
| Who gets what | Each phone gets the alerts its person sees, checked as they are now when it sends: their token's actor in the org, and `seesAlert`. A phone whose token was revoked or expired, or whose person left the org, is dropped |
| Registration | `PUT /api/v1/me/phone` with the Expo push token and the app's account key, made with the app's own token; one phone per token and org, so registering again replaces it. `DELETE /api/v1/me/phone` on sign-out; revoking the token stops pushes too. Sessions and tokens without a person can't register |
| Default | Yes: the org's first phone adds a `phones` channel (warning and up, no reminders), once (`orgs.phones_channel_added`, set once a phone channel exists, so a name another channel holds is tried again with the next phone). A person who signs in and allows notifications gets their org's alerts without setup; an admin who removes the channel keeps it removed. No reminders, because the Inbox already shows what is open |
| What a push says | A title and one line that Dock writes: the alert's title (without the error text a new or returning error quotes) and where it is (project · environment · service, or the server). Never the alert's message or command, which can quote logs. Resolved, again and still open say so in the title |
| Tap | The push's data is `{account, alert}`: the app opens `/alert/[account]/[id]`. A group (alerts raised together) is one push, "3 alerts", that opens the Inbox |
| Approve and Deny | A push about an open access request carries the app's `approval` category: Deny and Approve buttons. Both open the app (`opensAppToForeground`, plus `isAuthenticationRequired` so a locked iPhone unlocks first), which opens the alert with the decision asked for and runs it behind Face ID, as the app's own buttons do (ADR 2026-12-09-phone-approvals). Not decided in the background: Face ID can only ask with the app in front, a background button never reaches an app that was killed, and the person sees what they approve while Face ID asks. A token that can't decide gets the server's refusal on that screen |
| Sound and priority | Critical alerts as they open are high priority; resolutions are silent |
| Gone phones | Expo's ticket `DeviceNotRegistered` drops the phone. A delivery fails (and is retried) only when no push went through, so a retry repeats none. Expo refuses a whole request for one phone from another Expo project, so a refused batch is sent again one phone at a time, and a stray phone can't silence the others. A test of a phone channel no phone gets fails. Receipts aren't read: a phone that is gone a while later shows up as `DeviceNotRegistered` at its next push |
| Permission | The app asks after a sign-in, never at launch; it registers every signed-in account at each launch, so a new push token or a server that lost the phone catches up |
| Expo account | Pushes go without an Expo access token. If the Expo project turns on push security, the daemon needs one: a later change |

## Consequences

- More phone channels are for other rules, like critical alerts with
  reminders: the web's Add channel form names the phone channels there
  are and fills that in when phone is picked (mock B), and `dock alerts
  channel add <name> --phones` adds one from the CLI.
- Push works only in builds with an EAS project id and push credentials
  (EAS sets them up); Expo Go and simulators register nothing.
