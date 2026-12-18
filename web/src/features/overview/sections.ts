/**
 * The settings of a project, in page order: the palette's search reads
 * this. `words` are what people type looking for it. `scope` says whose
 * settings hold it on the Settings tab: "environment", each
 * environment's own; "project", the project's, which apply to every
 * environment. Kept free of React so the palette can load it cheaply.
 */
export const projectSettingSections = [
  {
    id: "variables",
    label: "Shared variables",
    scope: "environment",
    words: ["shared variables", "env", "environment variables"],
  },
  {
    id: "server",
    label: "Server",
    scope: "environment",
    words: ["server", "move", "which server", "placement"],
  },
  {
    id: "sleep",
    label: "Sleep",
    scope: "environment",
    words: ["sleep", "sleep after", "sleep now", "wake", "idle"],
  },
  {
    id: "compose",
    label: "Compose",
    scope: "environment",
    words: ["compose", "docker-compose", "import", "update from compose"],
  },
  {
    id: "log-drains",
    label: "Log drains",
    scope: "environment",
    words: ["logs", "syslog", "forward logs"],
  },
  {
    id: "delete",
    label: "Delete environment",
    scope: "environment",
    words: ["delete environment", "remove environment"],
  },
  {
    id: "close",
    label: "Close preview",
    scope: "environment",
    words: ["close preview", "remove preview"],
  },
  {
    id: "general",
    label: "Name",
    scope: "project",
    words: ["name", "rename", "address"],
  },
  {
    id: "placement",
    label: "New environments",
    scope: "project",
    words: ["placement", "kind", "which server"],
  },
  {
    id: "config",
    label: "Config file",
    scope: "project",
    words: ["export", "apply", "toml", "template"],
  },
  {
    id: "archive",
    label: "Archive",
    scope: "project",
    words: ["archive", "delete project"],
  },
] as const;

const scoped = (scope: "project" | "environment"): ReadonlySet<string> =>
  new Set(
    projectSettingSections.filter((s) => s.scope === scope).map((s) => s.id),
  );

/** The #hashes the project's own settings hold, for old links. */
export const projectScoped = scoped("project");

/** The #hashes an environment's settings hold, for links that name none. */
export const environmentScoped = scoped("environment");
