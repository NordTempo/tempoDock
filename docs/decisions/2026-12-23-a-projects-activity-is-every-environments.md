# A project's Activity is every environment's

Status: accepted (asked for by Saile); supersedes in part [2026-12-23-the-project-page-lists-its-environments](2026-12-23-the-project-page-lists-its-environments.md) (Activity's one environment and its switch)

## Context

A project's Activity showed one environment, with a switch for it in the
bar that no other project page had. Opening the tab moved every tab to the
right, and a page long enough to scroll moved New to the left.

## Decision

| Topic | Decision |
|---|---|
| Activity | The whole project's, newest first, at `/org/project?tab=activity`. A row says which environment it is about |
| The bar | The same on every project page: the project, the pages. No environment switch |
| One environment's activity | The organization's Activity filtered to it, from the environment's `···` |
| `/org/project/environment?tab=activity` | Opens the project's Activity |
| The scrollbar | Every page keeps room for it, so nothing moves when it shows |
