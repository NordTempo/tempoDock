# Phone approvals

Status: accepted (server design approved by the coordinator, 2026-12-09;
approval page from mock B, Saile's pick)

## Context

The phone app (ADR 2026-12-09-phone-app) signs in with the browser
approval that `dock login` uses and keeps a `cli: phone` token. Access
requests were decided only in a UI session: a token never decides, so an
agent can't approve what it asked. The phone is a token too, so it
couldn't approve either, and approving from a phone is the app's main
use.

The server can't tell a phone from an agent that calls the same API, and
it can't see Face ID happen: biometrics stay on the device, and checking
them from the server needs Apple's and Google's attestation services
plus a registered app for every Dock server. A passkey step-up would be
verifiable, but a phone app can't hold passkeys for self-hosted domains
it doesn't know in advance, and a browser hop on every approval is too
slow for the moment the app exists for.

## Decision

| Topic | Decision |
|---|---|
| Approver login | `POST /auth/cli` takes `approver: true`. The approval page says so in an Approves row under Access ("access requests: approve only your own phone") and its title names the client. The token it gives (`tokens.approver`) may approve and reject access requests, and check them |
| Who sees it | The person approving the login. Only they can tell their phone from an agent asking for the same thing, so the page has to tell them |
| Other tokens | Unchanged: API tokens, plain `dock login` tokens and MCP never decide |
| Own requests | No token decides a request it asked itself. The lock holds an approver login like any token, so a change it makes in a locked environment becomes a request that another login or person decides. "Own" is per token: the person's agent asks, their phone decides |
| Agent settings | An approver login is its person, not their agent: their own agent settings don't cap it. Their role does, and so do the organization's agent rules, which hold every token |
| Face ID | The app asks for Face ID (or the device passcode) before approve, reject, roll back and restart, and before it shows a request's values (which the server sends only to someone who may reveal them there). This is on the device only; the server trusts the approver login, not the biometrics |
| Seen after | The tokens list marks an approver login ("approves access requests") and the audit of its approval says so, so a person or admin finds and revokes one they didn't mean to give |
| Platform logins | A login can't be both: a platform login acts in no organization, so it has no requests to approve |

## Consequences

- Phones signed in before this approve nothing until they sign in again.
  The app says so when the server refuses.
- An approver login is as strong as a UI session for requests, for 90
  days, with no step-up after its approval. Signing out on the phone, or
  revoking `cli: phone` on the web, ends it.
- Someone who gets an approver token (a stolen unlocked phone, a backup)
  can approve requests until it is revoked. Face ID in the app doesn't
  stop a copy of the token used elsewhere.
- An agent can start an approver login, but a person has to approve it
  on a page that says what it is.
