# Design

The UI follows the **T3 style** mockups from Claude Design (2026-10-22).
They replace `ui-direction.html` (the earlier v2 direction) wherever the two
differ. Every new screen, and every screen migrated to the new look,
starts from these files.

| Where | Style | Mockups |
|---|---|---|
| Dock: projects, services, variables, members, servers, admin | A (T3 style) | `t3-style/app/` |
| Data panel in Dock | G (T3 style) | `t3-style/data/` |

## Files

- `source/` holds the originals as received. Open them in a browser; each
  is one self-unpacking page with every board.
  - `tempo-dock-redesign.html`: A1 to A5 (T3 style), B1 and B2 (platform
    console, who sees what), C1 to C3 (alternatives not chosen).
  - `database-viewer-styles.html`: A to F (alternatives not chosen), G1 to
    G9 (T3 style).
- `t3-style/` holds the chosen boards as plain HTML with inline styles,
  extracted from the originals, so they can be read without unpacking.
  The `<x-dc>` and `<helmet>` wrappers come from the design tool; ignore
  them. Font files are not included (see Fonts).

| Board | File |
|---|---|
| A1 Project overview | `t3-style/app/A1-project-overview.html` |
| A2 Service: deploys and live logs | `t3-style/app/A2-service-deploys-logs.html` |
| A3 Variables with staged changes | `t3-style/app/A3-variables-staged.html` |
| A4 Workspace members and roles | `t3-style/app/A4-members-roles.html` |
| A5 Project graph view | `t3-style/app/A5-project-graph.html` |
| B1 Platform console (operators only): servers | `t3-style/app/B1-platform-console-servers.html` |
| B2 Who sees what: navigation and roles | `t3-style/app/B2-navigation-and-roles.html` |
| G1 Table and row details | `t3-style/data/G1-table-row-details.html` |
| G2 All tables | `t3-style/data/G2-all-tables.html` |
| G3 SQL editor | `t3-style/data/G3-sql-editor.html` |
| G4 Edit mode and review | `t3-style/data/G4-edit-mode-review.html` |
| G5 Everything about one record | `t3-style/data/G5-everything-about-one-record.html` |
| G6 Schema map | `t3-style/data/G6-schema-map.html` |
| G7 Agents and MCP | `t3-style/data/G7-agents-mcp.html` |
| G8 Access | `t3-style/data/G8-access.html` |
| G9 Activity | `t3-style/data/G9-activity.html` |

Later files hold the mocks a feature's direction was picked from:
`environment-lock.html`, `jobs.html`, `run-command.html` and
`container-terminal.html` (A picked). `ui-direction.html` is the superseded v2
direction.

B1 and B2 are structure references (what the operator console holds, which
navigation each role sees); style them as A. The console Dock builds is
B2 for operators; the workspace switcher
of the boards is the organization switcher.

## Tokens

Measured from the mockups (most used first). Put them in Tailwind theme
variables once, not as literals in components.

### A: the app

| Token | Value |
|---|---|
| Sidebar background | `#000`, set off by a 1px line |
| Page background | `#000` |
| Panel, hover, selected row | `#0b0b0c`, `#141416`, `#1c1c1f` |
| Lines | `#1f1f22` (dividers), `#161618` (subtle), `#2c2c30` (controls) |
| Text | `#fafafa` primary, `#e4e4e7` secondary, `#b9b9c1` muted (faint is the same tone); `#8b8b94` only for disabled controls (2026-11-17, pick D) |
| Live, healthy | `#4ade80` (dot and text), `#14261b` tint |
| Staged, warning | `#fbbf24`, `#fcd77a` text, `#2a2210` / `#17140b` tints, `#3a2f12` border |
| Failed | `#f87171` |
| Links, info | `#93c5fd` |
| Sans | Inter (weights 400, 500, 600) |
| Mono | JetBrains Mono (ids, hashes, images, logs, values) |
| Sizes | 24px page titles, 16px section headings, 15px body, 14px meta, hints and table heads, 13px buttons and selects, 12px tags and keys (2026-11-17, pick D: blind reviewers found smaller grey text tiring) |
| Radius | 6px controls and rows, 8 to 10px panels, 999px dots and badges |
| Layout | sidebar 248px with the organization switcher, search, project tree and the organization's pages; main column with a 52px header bar and 24px 28px content, one centered column for every page (max 1400px) |
| Root size | 14px, so Tailwind's spacing scale is 14/16 of the usual: a size that must be exact (24px targets) is written in px |

### G: data panel

| Token | Value |
|---|---|
| Page background | `#000` |
| Sidebar | `#000` with a 1px line, `flex: 1 1 240px; max-width: 264px` |
| Raised surfaces | `rgba(255,255,255,.03)` to `.05`, `#191a1d` popovers |
| Lines | `rgba(255,255,255,.06)` dividers, `.08` controls, `.04` grid |
| Text | `#f5f5f5` primary, `#a3a3a3` secondary, `#8a8a8a` muted, `#525252` faint |
| Accent | `#346bf1` (primary buttons, selection `rgba(52,107,241,.12 to .16)`), links `#7da2ff`, hover `#a8c0ff` |
| Added, removed | `#86efac`, `#fca5a5` |
| Sans | system stack: `-apple-system, BlinkMacSystemFont, 'Segoe UI', system-ui, sans-serif` |
| Mono | `ui-monospace, 'SF Mono', Menlo, monospace` (cells, SQL, keys) |
| Numbers | `font-variant-numeric: tabular-nums` everywhere |
| Sizes | 12 to 13px body, 11px meta, 14px titles |
| Radius | 8px controls, 10px panels, 4px small tags, 9999px pills |
| Heights | 28 to 32px rows and controls, 36px header controls |

Inside Dock, the data panel keeps G's grid, editor and review screens but
sits in A's shell (sidebar, header, colours for status). The mockups show
it on its own, from when it also shipped as a standalone server.

## Rules that still apply

- Dense, quiet, no decorative card chrome, minimal copy, no em dashes.
- No continuously repainting animations (spinners, pulse, shimmer).
- True black (`#000`) pages in both styles; panels, hover and selection
  are the few raised steps above it (2026-11 UI pass).
- One confirmation: the kit's `Confirm`, a small modal that asks the
  question ("Roll back to r7?"), says what happens in plain words and names
  the action on its button. The safe button has focus. `typed` (type the
  name) only for destructive changes that can't be undone.
- Feedback: `notify()` (ui/notice.tsx) says an action went through; static,
  gone after a few seconds. Dialogs end in one footer: the error or why it
  can't submit on the left, Cancel and the named action on the right.
- Keyboard first: every action reachable without a mouse, visible focus.

## Structure (2026-11 redesign)

- **Navigation**. One menu down the left of every page (`shell/Sidebar.tsx`):
  the organization switcher (the Platform console in it for operators),
  the organization's views (Projects, Errors, Analytics, Images, Status
  pages, Activity), and at the foot what deploys, Search (the palette,
  Cmd+K: pages, settings sections, actions, `dock` commands and help topics
  in one list), Inbox with its count, Settings (the organization's) and
  the account (account, Help, Log out). Below 1024px a top bar stands in
  for it, with the views in a menu. The console has a menu of its own.
  It is the same on every page and always about the whole organization;
  Errors, Analytics, Images and Activity have a project filter of their
  own (`?project=`, `ProjectPicker` in `web/src/shell/scope.tsx`).
- **The path bar.** Everything inside a project has one bar along the top
  (`ui/PathBar.tsx`): `project / service / environment`, each part a switch
  (the last two keep the page and Monitor's time), then the pages there,
  then the actions. A project's bar has only the project, so it stays put
  from page to page.
  A service's are in `features/service/tabs.ts`, every one of them a tab.
  Under 1320px the pages get their own row.
- **Help.** `?` (the key, or Help in the account menu) opens a panel at the
  right edge, beside the page, on the topic for where you are: one line
  on what it is, the things to do there with their `dock` commands, what
  to watch out for, related topics, a link into the guide, and the page's
  keys. Topics are short and live in `web/src/features/help/topics.ts`;
  routes map to them in `where.ts`. `/$org/help/$topic` and
  `/$org/help/guide/$page` give a topic and a guide page an address.
  Sticky bars sit at `--shell-top`. There is no second command bar.
- **One shape at every level**. Org, project, service and
  server pages: a header with the name, its state, one primary button
  (plus at most one everyday action beside it, Restart on a service) and
  a `···` menu (`MoreMenu` in `ui/kit.tsx`) holding every other action in
  one order: operate, connect, then archive or delete in red. In a
  project the header is the path bar. Settings is the last page in it.
- **Phones.** The header and tabs scroll away with the page. A table keeps
  the columns that tell its rows apart and moves the rest under them;
  nothing you need sits off the right edge. Key hints are hidden and a
  window's close button says Close.
- **Pages.** An organization's home is Projects: alerts about no project,
  then every project, those that need you first and the rest by name, as
  cards joined by hairlines or as lines (the choice stays on the browser).
  Each is a mark (a dot, or ▲ that shows why when pointed at or focused
  and opens the Inbox, or the failing service before its alert opens), the
  name, a small map of the services in the environment its page opens on
  (production, if it has one), each a link to its page, then the
  project's address and last deploy. Past three services a card draws
  three and a line two, and how many more. Past 12 projects there is a
  filter and a sort; a project page
  lists every environment, each a line that opens to its services
  (`features/overview/Environments.tsx`): production open, pull requests
  last and closed. What needs you has a yellow ▲ and no words; pointing
  at it says why, pressing it opens what helps. Everything about one
  environment (lock, move, sleep, changes to apply) is inside it.
  Activity, Compare (two environments side by side, once there are two)
  and Settings are pages under it; an environment's address
  (`/org/project/env`) is the project's page with it open. A
  service's pages are in `web/src/features/service/tabs.ts`. Uptime checks
  are set up in Settings. Releases is releases and activity, and a release
  opens under it; Run is one-off commands, scheduled jobs and a shell in
  the running container.
- **Monitor.** The service's signals stacked on one time axis (requests,
  failed, response time, CPU), a line through all of them where each
  release went live. Under it a row of views, each with what explains a
  bump: Logs, Requests, Traces, Errors and Resources (Logs and Resources
  without a domain). The tab counts the open errors. The range and the
  stretch picked on the charts hold for every view and are in the address.
- **Settings**. A service's Settings is one page, its sections listed
  on the left (sticky, the one in view marked, a dot where changes wait
  for Apply) and one column of rows (860px at most, so a value
  and its chevron stay close), one setting per row, in sections named
  after the job: Source, Running, Deploys, Health and
  uptime, Domains, Backups, Archive (`SettingsSection` in
  `ui/sections.tsx`). Source is one "Deploys from" row (repository ·
  branch · path) when it has a repository; what pushes did is on
  Releases, deploying a commit is in the header's Deploy. The
  organization's Settings lists its pages on the left, and so does a
  project's: the project itself (Name, New environments, Config file,
  Archive), then each environment (Shared variables, Server, Compose,
  Log drains, Delete), one row per setting (`SettingRow`) in sections.
  The column picks whose settings show. Each section has an anchor
  (`settings#domains`) that links and search use. A setting has one home, at the level it applies to; a
  service's Variables tab shows what it sees, grouped by where each is
  set.
- **Overview.** One column: status, a failed deploy with its cause, where the same image
  works and how that environment's settings differ, and the fix that
  fits, then what else needs attention (first a release that made
  requests fail), the signals (requests, failed, CPU, memory) compared
  with before the newest release,
  the service in the middle of its domains and the services it is
  connected to (two lists on a phone) beside facts (each a row into its
  home in Settings or Monitor), the deploy in flight, the three newest
  releases. All of them are on Releases; Connect from your machine is in the header's
  `···`.
- **Width.** Every page sits in one centered column, at most 1400px
  (`max-w-page`); the bars over it span the pane with their content in
  the same column. A form or short text stays at the column's left edge.
  A rail under the bar (project settings, help, a site's analytics) sits
  inside the column; a rail from the top (organization settings) is a
  sidebar and the column centers beside it. Below 1400px, side columns
  (members' roles, analytics' side panel) move under the main one.
- **Help.** `/org/help` explains Dock's words; "What's this?" links point
  into it from where a concept appears.

## Patterns

- **Keys mean one thing everywhere.** N adds to the page's list (service,
  variable, domain, member, token, server), S opens settings, / filters,
  D deploys, R restarts, B rolls back, digits pick the nth item or view, G
  then a letter switches tabs, ? lists the keys, Cmd+K searches.
- **One primary per view.** The header's Deploy is primary until changes
  wait to apply; then the header's Apply is. Page actions next to it are
  secondary.
- **Changes wait to apply.** Variables, settings, domains and volumes are
  saved first ("waiting to apply") and go live together with Apply. A
  service's header holds the count and Apply (Ctrl Enter) on a line under
  its actions; the count (A) opens a review drawer from the right with the list,
  the downtime warning and Discard.
  Apply takes every change in the environment, so where that reaches
  beyond the service in view, or stops one for a moment, it opens the
  review first, which lists this service's changes and then the others'.
  The Deploy window lists the service's own changes, which a deploy
  takes live too. Shared variables, with no service header, keep the review as a
  panel on the page.
- **Settings rows.** One shape for every row: a label and the value as
  text, a value left on its default dimmed; the whole value opens a small form (with the explanation in it); Save,
  Cancel, Esc. A row that can't be changed here has no chevron. Links
  and buttons go in the form, not beside the value; Copy, for a value
  people paste elsewhere (a webhook URL), is the one exception, since
  people who can't edit need it too. Only settings are
  rows; events and actions live elsewhere.
- **Row actions.** The action a list exists for (Restore, Show, Retry)
  stays visible on every row; rare and destructive ones go in the row's
  `···`.
- **Tables and lists** sit on the page under a hairline, with no box; status in tables and headers is a tinted chip; the page header is two lines, the way up over the title (chosen in blind direction trials, 2026-11).
- **Rows that open something** show a pointer, a hover and a chevron in
  their last cell; the whole row is the target.
- **One component vocabulary.** An action in a row or list (Reveal, Edit,
  Retry, "Show all") is a small bordered button like every other button;
  only inside running text is it a link. Segmented choices (ranges,
  views) are underlined like the section tabs. Key hints stay on buttons
  (a blind trial that hid them lost discoverability).
- **A failure is said once**. On a service's Overview,
  everything that needs a look is one "Needs attention" list under the
  status line: a row each (a release that made requests fail, a fresh
  failed deploy, vulnerabilities in the
  live image, a down uptime check, a domain), a coloured mark, what is
  wrong and its one action. Elsewhere it is state: a chip, a dot, a count,
  or the project's problems.
- **Destructive buttons** are red outlined on pages and filled red in the
  confirmation that runs them; every removal that can't be undone asks
  first, saying what stops working. A confirmation leads with what is
  lost.
- **Disabled** looks the same on every button: outlined, faint text, with
  the reason next to it where there is one. A destructive one stays dim
  red, so it still reads as dangerous.
- **Fields** (inputs, selects, checkboxes) have a 3:1 edge on black.
- **Targets** are at least 24px: buttons, inputs, selects and standalone
  links (by padding taken back with a negative margin).
- **Defaults** show in place, the value alone and dimmer: on settings
  pages the editor shows the default as its placeholder and offers Use
  default; in tables with a tooltip.
- **Words.** Plain words over product terms ("Going live", "Before it goes
  live", "Wait after start"): replaced (not superseded),
  traffic moved, downtime, waiting to apply, reached at, memory limits (not reserved),
  "1 CPU (default)".

## Fonts and performance

A uses Inter and JetBrains Mono. Ship them self-hosted as Latin-subset
woff2 with `font-display: swap`, loaded by the shell CSS, not by route
chunks, and count them in the initial-load budget (`make perf`). Fall back to
the system stacks. G uses system fonts only.
