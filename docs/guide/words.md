# Words

| Term | Means |
|---|---|
| Project | A group of environments, e.g. `shop` |
| Environment | `production`, `staging`, ...: a set of services on one server with a private network. Its organization says which servers it runs on |
| Server | A machine running the environments organizations put on it, open to every organization or some |
| Service | One container, built from source or a prebuilt image |
| Release | An immutable image + resolved config. Every deploy, rollback, restart and config change creates one |
| Variable | Shared (environment-level) or service-level, staged before it goes live |
| Domain | A public hostname routed to a service |
| Volume | A named Docker volume mounted into a service. Makes the service stateful |
| Token | An API credential with a scope (`read`, `deploy`, `admin`), optionally limited to a project or environment |
