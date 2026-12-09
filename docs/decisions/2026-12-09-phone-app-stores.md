# Phone app in the stores

Status: accepted (decided by the agent, 2026-12-09; accounts, the review
server and every submission are Saile's)

## Context

The phone app ([2026-12-09-phone-app](2026-12-09-phone-app.md)) reaches
people through the App Store and Google Play. Both want builds they can
install, a listing, a privacy policy and a support address, answers on
what the app collects, and a way for their reviewers to sign in. Signing
in is the hard part: the app has no accounts of its own; it signs in to
a Dock server someone runs, through that server's browser approval
(`/auth/cli`). The public demo (ADR 0100) can't host it: it refuses every
POST but signing in to its shared account, so the app's approval can't
start, and its hourly reset would revoke a reviewer's token mid-review.

## Decision

| Topic | Decision |
|---|---|
| Builds | EAS from the cloud, three profiles in `mobile/eas.json`: `development` (a dev client, `expo-dev-client`, installed by link), `preview` (the release app installed by link: ad hoc on iOS, an APK on Android) and `production` (store builds). Node and pnpm pinned to CI's |
| Versions | `appVersionSource: remote`: EAS keeps the build number and version code and raises them on every production build, so nobody edits them. `version` in app.json is what people see, the app's own semver: 0.x while Dock is 0.x, raised by hand for each store release |
| Submitting | `eas submit` to TestFlight and to Play's internal track as a draft (Play takes only drafts until the app's first release, and the first upload by hand). A release to everyone is a click in each console |
| Names | "Tempo Dock" in the stores, where "Dock" alone is taken and says nothing; "Dock" on the home screen (app.json `name`) |
| iOS settings | `usesNonExemptEncryption: false`: the app's only encryption is the system's HTTPS and keychain, which is exempt, so no export questions per build. The Face ID usage string comes with `expo-local-authentication`'s plugin entry, and notifications need none: iOS asks with its own text |
| Android permissions | What the libraries add, minus what the app never uses: external storage and drawing over other apps are blocked (`blockedPermissions`). Internet, vibration and biometrics stay; push adds its own when it lands |
| Privacy | dock.nordtempo.com/privacy: the app keeps the server address, organization, email and token in the keychain, talks to the servers you add and, with notifications allowed, to Expo's push service; it sends NordTempo nothing. It covers the site's cookieless analytics too. The store answers name one thing, the Expo push token: Apple's Identifiers › Device ID (app functionality, not linked, no tracking), Google's Device or other IDs (collected, not shared, optional, app functionality). Expo keeps the token but not what a push says, and people's own servers are neither NordTempo nor a partner; the reasoning against each store's definitions is in `mobile/store/README.md` |
| Support | dock.nordtempo.com/app: signing in, what the server needs, the three errors people hit, and the contact address |
| Listing | Plain text files in `mobile/store/`, one per store field, within the field's limit, pasted into the consoles. The description names only what the build does |
| Review sign-in | A review server: `dock-demo -reviewer` runs the demo's image and seed on a config without `[demo]` (`deploy/demo/review.toml`), so signing in is ordinary and the app's browser approval works. Its last user is `reviewer@acme.example`, an admin of Acme (approvals need an admin), with the password from `DOCK_REVIEWER_PASSWORD`. `-reset 0` keeps it, and every token, until the container restarts. It runs on the fake runtime: deploys, rollbacks and approvals act on nothing real. The address goes in the review notes, the email and password in each console's sign-in fields, nowhere public |

## Consequences

- Saile opens the accounts (Apple Developer and Google Play as NordTempo
  with a D-U-N-S number, an Expo account), runs `eas init` once, and
  hosts the review server. The steps are in `mobile/README.md`.
- An admin on the review server can do what an admin can, such as add a
  webhook alert channel that makes the server call an address. Only the
  stores' reviewers hold its password; it goes on a server that runs
  none of NordTempo's own apps.
- The review server takes a new release like the demo: its service is
  deployed again, which restarts it from the seed and signs reviewers
  out. Do that between reviews, not during one.
- A store release follows the app, not Dock's releases. An app that
  needs a newer API says so at sign-in; the support page tells people to
  update the older side.
