# A larger app catalog

Status: accepted (decided by the agent, asked for by Saile)

## Context

The built-in catalog ([0083](0083-app-templates.md)) has 34 templates.
People choosing a self-hosted platform expect the apps they already run
to be one click away, and the lists they browse (self-hosting
directories, GitHub stars) name a few hundred. A template that fails on
first deploy costs more trust than a missing one, so growth needs a bar
every entry clears, not a count.

## Decision

| Topic | Decision |
|---|---|
| What gets in | Apps people ask for: high in self-hosting directories and by GitHub stars, still maintained, with an official (or the project's own) image for linux/amd64 and linux/arm64 |
| The bar | Each template deploys on a fresh server with `e2e/templates.sh` (first releases live, the domain answers without a 5xx) before its PR merges. Images are pinned by digest with a `track`. Every path the app writes is a volume. Secrets are generated; an app that lets its admin be set from variables gets inputs for it rather than a default password. A health check path where the app has one |
| Left out | What [0083](0083-app-templates.md) already leaves out (the Docker socket, host networking, UDP or extra public ports, GPUs, services sharing a volume), and also: apps that need two domains, apps nobody can sign in to without an outside account or a mail server (OAuth-only, magic links only), and apps that run code or reach the private network with no sign-in at all, unless the template sets a password (code-server) or keeps them private (Node-RED, Adminer, changedetection.io, MeTube) |
| First visitor | An app whose first visitor creates the admin, that comes with a default sign-in, or that has no sign-in of its own is `private`: its main service starts behind a Dock login, so only the org's members can open it. The owner sets it up, then opens it to everyone (`dock access public`), as its notes say. A notice to be quick still left a window in which anyone who found the domain could take the app. Apps meant to be reached by clients without a browser (push topics, say) and tools that keep nothing on the server stay public |
| Categories | A fixed list of 18 (`apptemplates.Categories`): ai, analytics, automation, chat, content, crm, databases, dev, docs, email, files, finance, internal tools, media, monitoring, personal, productivity, security. The catalog test refuses a built-in template outside it; organization templates may name any |
| Licences | Each file states the app's licence; source-available ones say so (`Sustainable Use License (source available)`). Templates point at upstream images and copy nothing from them. Marks come from Simple Icons (CC0 1.0) where it has one; the rest show the app's initial. `catalog/NOTICE` covers both |
| Batches | One PR per batch of about 20 templates, each tested on its own, so a batch lands and reverts alone |
| ClickHouse | Templates that need it (event stores, observability) wait for the ClickHouse database template and use it, rather than carrying their own server config |

## Size

The catalog stays embedded and is parsed once on first use. Measured at
55 templates: parsing all of them takes 0.56 ms (about 10 µs each), and
the `GET /app-templates` answer is 79 KB of JSON, most of it marks. Both
grow linearly: at 300 templates about 3 ms once per process and about
430 KB before compression. The parse never matters; the answer is what
the picker loads when it opens, so the picker work (the amendment below,
once its design is picked) measures it and trims the list to what the
picker shows if it is slow to open.

## Left out of the first batches

| App | Why |
|---|---|
| Vikunja | Its image runs as a non-root user and has no files directory, so a new volume is root's and it can't write there. Any image like that needs Dock to hand a new volume to the image's user first |
| Excalidraw | Published only as commit tags, which a track can't follow |
| Mattermost | Team Edition has no arm64 image |
| AnythingLLM | It keeps the settings chosen in its UI (provider, keys, password) in a file outside its storage directory, and its entrypoint ignores a start command, so a template can't move that file onto a volume: every redeploy would reset it |

## Picker

At a hundred templates the picker's one scrolling list got long. Of
three mocks (a category rail, category words above the list, browse
first), Saile picked the words. The 18 categories, with counts, sit in
one line of words above the picker's two columns; "this organization"
comes first when the org has templates. A word shows only that
category. Search still covers every template, grouped by category, and
picking a word clears it. On a phone the words scroll sideways, and
the form sits below the list. At 126 templates `GET /app-templates`
is 173 KB, fetched when the picker opens; that is small enough to
keep loading the whole list.
