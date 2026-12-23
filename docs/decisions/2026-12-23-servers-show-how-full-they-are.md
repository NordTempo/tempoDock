# Servers show how full they are

Status: accepted (Saile's pick, mock B "How full")

## Context

The Servers page showed the memory limits of a server's services, added
up, as "reserved". Nothing is reserved: a limit is the most a service may
use. A server with many small services showed 461% while a quarter of its
memory was free, which read as a bug or an emergency.

## Decision

| Topic | Decision |
|---|---|
| Servers page, `dock server list`, MCP | Memory used now, of the server's total |
| Nearly full | Amber, with a line above the table, while the server is online and its memory alert is open. One threshold, the alert's |
| Gone | The line above the table with each kind's percentage. It also said when no server takes a kind: Takes on each row does, and creating such an environment is refused with the reason |
| Limits | On the server's page (Memory) and in `dock server show`, as what the limits of its running services add up to. Stopped, asleep and never deployed services aren't counted |
| API | `running_services` and `running_limit_bytes` replace `reserved_memory_bytes` |
| New environment | A server's free memory is what is free now |
| Placement and moves | Unchanged: they still weigh every service's limit, and the texts say "left after limits" instead of "free" |

## Consequences

- Scripts reading `reserved_memory_bytes` have to change.
- The New environment dialog can show a server with free memory that
  automatic placement passes over, until placement is decided again.
