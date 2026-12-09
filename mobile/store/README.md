# Store listing

What the App Store and Google Play ask for, one file per field. Paste
them into App Store Connect and the Play Console; the consoles are the
copy people see.

| File | App Store field (limit) | Google Play field (limit) |
|---|---|---|
| `name.txt` | Name (30) | App name (30) |
| `subtitle.txt` | Subtitle (30) | |
| `short-description.txt` | | Short description (80) |
| `description.txt` | Description (4000) | Full description (4000) |
| `keywords.txt` | Keywords (100, commas, no spaces) | |
| `whats-new.txt` | What's New in This Version (4000) | Release notes (500) |
| `review-notes.txt` | App Review Information › Notes (4000) | App content › App access › instructions |
| `play-icon.png` | | App icon (512×512) |
| `play-feature-graphic.png` | | Feature graphic (1024×500) |

The App Store's icon comes from the build. `play-feature-graphic.png`
is `feature-graphic.html` in headless Chrome at 1024×500.

## Addresses

| Field | Address |
|---|---|
| Privacy policy (both) | https://dock.nordtempo.com/privacy |
| Support URL (App Store), website (Play) | https://dock.nordtempo.com/app |
| Marketing URL (App Store) | https://dock.nordtempo.com |
| Contact email (Play) | dock@nordtempo.com |

## Sign-in for reviewers

Both stores need an account to try the app with. It is on the review
server, `review.nordtempo.com` (`dock-demo -reviewer`, see
`mobile/README.md`):

- App Store: App Review Information › Sign-in required, user name
  `reviewer@acme.example`, password the server's
  `DOCK_REVIEWER_PASSWORD`.
- Google Play: App content › App access › All or some functionality is
  restricted, with the same two and `review-notes.txt` as instructions.

The password lives in the consoles and the server's variables only.

## Privacy answers

- App Store, App Privacy: **Data Not Collected**. The app talks only to
  the servers people add; nothing reaches NordTempo or a partner.
- Google Play, Data safety: **no data collected, no data shared**. Data
  is encrypted in transit: yes. People can ask for their data to be
  deleted: signing out revokes the token, deleting the app removes the
  rest.
- With push in a build, the phone's push token reaches Expo. Then the
  App Store answer becomes Identifiers › Device ID, for App
  Functionality, not linked to the person, no tracking; and Play's
  Device or other IDs, collected and shared with Expo, for App
  functionality. Update the privacy page in the same change.

Content rating questionnaires: no violence, no user-generated content
shared between people, no gambling; the Play target audience is 18 and
over (a tool for people who run servers).

## Screenshots

| Store | Size | How many |
|---|---|---|
| App Store, 6.9" iPhone (covers every smaller iPhone) | 1320×2868 or 1290×2796, portrait | 1 to 10 (5 below) |
| Google Play, phone | 1080×1920 (9:16; no side longer than twice the other) | 2 to 8 (5 below) |

No iPad screenshots: the app is iPhone only (`supportsTablet: false`).
PNG or JPEG, no transparency.

Take them on phones with a preview build signed in to the review
server, so they show the app as it is and the sample company:

1. Inbox with "Users affected" and "Waiting on you", an alert open,
   Services, Activity filtered to Agents, the sign-in code screen.
2. iPhone: an iPhone 16 Pro Max or 17 Pro Max screenshots at 1320×2868
   as is. In the simulator on a Mac: `xcrun simctl io booted screenshot
   inbox.png` with an iPhone 17 Pro Max booted.
3. Android: phones take 1080×2400, which Play refuses (longer than 2:1).
   Crop to 1080×1920 from the top below the status bar, for example
   with `magick shot.png -gravity north -chop 0x120 -crop 1080x1920+0+0 out.png`,
   or take them in an emulator set to 1080×1920.

## Before each submission

- Every feature `description.txt` names is in the build, and
  `whats-new.txt` says what changed since the last one.
- The privacy answers above still match the build (push changes them).
- The review server runs and the reviewer can sign in.
