# A page with every database

Status: accepted (Saile's pick, mock A "Table")

## Context

A database belongs to one environment of one project, and was only seen
there. To know whether every database is backed up you opened each
project. The page is also where databases that several projects share will
be.

## Decision

| Topic | Decision |
|---|---|
| Where | `Databases` in the left menu, after Projects, for everyone in the organization |
| What it lists | Every service that holds a database, in one table: project and name, type, the services that use it, memory, latest backup, server. Pull requests' are left out |
| Environments | One at a time, production first. An environment with a failed backup is marked on its name |
| Memory, not size | A database's size and connections are only known by asking it. The list asks nobody: it shows the memory Dock already samples |
| Who sees what | What they see in the projects. Without variables access a database has no services beside it; server names are for those who see servers |
| The command | `dock db list` |

## Consequences

- `databases` is a page's address now, so no new project can take that
  name. One that has it is reached by the command line, where
  `dock project rename` gives it another.
