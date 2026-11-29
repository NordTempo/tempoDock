# Roadmap

Dock is at 0.x and runs NordTempo's production. Milestones M0 to M6 are
done, from the first deploy loop to the open-source release on
2026-11-16. What shipped is in the
[releases](https://github.com/NordTempo/tempoDock/releases) and the
[decisions](decisions/README.md); this page is what's left.

## Backlog

- Object storage buckets for apps, and an S3-compatible bucket as a
  template.
- NATS and RabbitMQ templates.
- Shareable project templates.
- Replicas of a service on one server.
- `dock run --local` with an environment's variables.
- Agent sandboxes: an environment per branch or task, with a TTL.
- Cost per project.
- Links across errors, traffic, logs and releases.

## Not doing

- Paid hosting, open signup and billing ([vision](vision.md)).
- HA Postgres, and autoscaling across servers.
- A mail catcher for previews: few apps need it, and mail providers cover
  it.
- Domain purchasing.
- A built-in AI chat panel: the MCP endpoint covers it.
