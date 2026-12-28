# Layout checks

Run `pnpm dev` in `web`, then open `/tests/overflow.html`. No backend is
needed. The page reports `PASS: horizontal overflow` in its title or throws
with the failed assertion.

Check at 320, 390, 768, 1280 and 1920px. The fixture exercises the real Dock
and data-panel action buttons with long CLI hints at both viewport edges,
using hover, keyboard focus, Escape and scrolling. It also verifies both
audit-table variants wrap long rows without widening the page, and that a long version name neither
widens the console's menu nor wraps its row.
Append `?scrollbar` to exercise classic scrollbars as well.

The fixture is a dev-only entry, not part of either production build.

# Org switch

Open `/tests/org-switch.html` under `pnpm dev`; no backend. It runs the
real route tree against a fetch fixture with two orgs: switching while a
link to the old org preloads must end in the new org with no failed page,
and a loader whose query was cancelled must load again instead of showing
"This page didn't load". The title says `PASS: org switch` or the console
has the failed assertion.

# Not live

Open `/tests/not-live.html` under `pnpm dev` at 320, 390, 768 and 1280px;
no backend. It runs the real shell over a fetch fixture and a fake live
stream, in the org shell and the console, on a scrolled page: a drop
shorter than two seconds shows nothing, a longer one shows the strip under
the top bar (covering none of its controls, the page bar below it), and
the stream coming back or Reconnect clears it. The title says
`PASS: not live` or the failed assertion.

# Images table

Open `/tests/images.html` under `pnpm dev` at 320, 390, 768, 1024, 1280,
1400 and 1920px; no backend. It runs the real Images page over a fetch
fixture with a long image name and an image twelve services use: a short
name stays on one line and no column is cut off. The title says
`PASS: images table` or the failed assertion.

# Organizations

Open `/tests/orgs.html` under `pnpm dev` at 320, 390, 640, 768, 1024,
1280, 1310, 1400 and 1920px; no backend. It runs the real Organizations page
over a fetch fixture with ten admins, a long organization name and an
organization with no admin: every column fits, and neither the details
nor People grow wider than their space. The title says
`PASS: organizations` or the failed assertion.

# Memory table

Open `/tests/memory.html` under `pnpm dev`; no backend. It re-sorts a
server's memory table over a few live updates, with two organizations that
have the same project, environment and service, and a database with its
backup helper: one row per part, and no two rows read the same. The title
says `PASS: memory table` or the failed assertion.

# Hidden variables

Open `/tests/hidden-variable.html` under `pnpm dev`; no backend. It edits
an organization's and a project's variable whose values aren't shown:
saving a blank sends nothing, saving a typed value sends it. The title
says `PASS: hidden variables` or the failed assertion.
