# No environment menu

Status: accepted (Saile's pick, mock A). Amends [2026-12-17-no-project-menu](2026-12-17-no-project-menu.md) (the environment's `···` goes too) and [0070](0070-sleeping-environments.md) (its sleep actions move to the environment's settings)

## Context

After the project's `···` went, the environment row's `···` held Clone,
Sleep after, Sleep now, Close preview and (operators) Move. Each was a
second door to something with a home, or had none. The environment's
settings (the Settings tab with the environment picked) already held its
server and Move.

## Decision

| Item | Where it lives |
|---|---|
| Clone into a new environment | The New environment dialog's Start: Clone of |
| Move to another server | The Server row of the environment's settings (unchanged) |
| Sleep after, Sleep now | A Sleep row under Where it runs, for non-production environments: when it sleeps, Change (admins, not previews), Sleep now while a service runs, Wake while it sleeps |
| Close this preview | A Close section ending a preview's settings, where other environments have Delete |

The New environment dialog gets a Server select for operators
([2026-12-17-choosing-a-new-environments-server](2026-12-17-choosing-a-new-environments-server.md)).
The environment row holds Lock (or its pill) and New service.

## Consequences

- No `···` on a project page: what changes an environment is in its
  settings, found by the palette too.
- Putting an environment to sleep takes a trip to Settings; the CLI's
  `dock env sleep` stays one command.
