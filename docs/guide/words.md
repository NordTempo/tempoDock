# Words

| Term | Means |
|---|---|
| Project | A group of environments, e.g. `shop` |
| Environment | `production`, `staging`, ...: a set of services on one server with a private network. Its organization can name the servers it runs on; otherwise its kind, production or non-production, decides |
| Server | A machine running apps. It accepts production and/or non-production environments, from every organization or some |
| Service | One container, built from source or a prebuilt image |
| Release | An immutable image + resolved config. Every deploy, rollback, restart and config change creates one |
| Variable | Shared (environment-level) or service-level, staged before it goes live |
| Domain | A public hostname routed to a service |
| Volume | A named Docker volume mounted into a service. Makes the service stateful |
| Token | An API credential with a scope (`read`, `deploy`, `admin`), optionally limited to a project or environment |
