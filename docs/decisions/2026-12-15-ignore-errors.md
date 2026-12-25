# Ignore errors

Status: accepted (decided by the agent, asked for by Saile); amended by [2026-12-25-known-noise-is-not-an-error](2026-12-25-known-noise-is-not-an-error.md) (a short built-in list)

## Context

Some errors are noise nobody will fix: a client sending a malformed ID,
a library logging a reset connection. Resolving one only lasts until the
next occurrence, when it comes back as regressed and alerts. The errors
page needs a way to say "never show me this again".

## Decision

| Topic | Decision |
|---|---|
| Model | An ignored issue is a resolved issue with `ignored_at` and `ignored_by` set (migration 0156). Every open list, facet and count already leaves resolved issues out, so nothing else filters |
| Seen again | It keeps counting (count, last seen, trend) and stays resolved: no regression, no alert |
| Retention | Ignored issues never age out, so the fingerprint stays ignored when the error comes back months later. Their hourly counts still prune |
| Undo | Stop ignoring clears the two columns; the issue stays resolved and regresses when seen again |
| Permission | ResolveError's: deploy scope in the issue's environment. Audited as `error.ignore` and `error.unignore` |
| Surfaces | `POST` and `DELETE /api/v1/errors/{id}/ignore`, `dock errors ignore` and `unignore`, an Ignore button in an open issue. "Show resolved and ignored issues too" lists them, folded with the quiet ones |

## Left out

- Ignore rules by pattern (title regex, per service). One issue at a
  time covers the case that asked for it.
- Ignoring for a while (snooze). Resolve already covers "until it
  happens again".
