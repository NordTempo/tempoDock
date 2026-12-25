import type { TextSettingKey } from "./settings";

type Section = {
  id: string;
  label: string;
  words: readonly string[];
  settings?: readonly {
    label: string;
    edit?: TextSettingKey;
    words?: readonly string[];
  }[];
  stateful?: true;
};

/**
 * The sections of a service's Settings page, in order, for the palette's
 * search: each id is a section's anchor on the page (settings#domains).
 * `words` are what people type looking for it. `settings` are rows search
 * also finds by themselves while that service is open, named as on the
 * page: one with `edit` opens in its editor (?edit=port), another its
 * section. Kept free of React so the
 * palette can load it cheaply.
 */
export const serviceSettingSections = [
  {
    id: "source",
    label: "Source",
    words: [
      "image",
      "repository",
      "github",
      "gitlab",
      "gitea",
      "forgejo",
      "build",
      "dockerfile",
      "previews",
      "pull requests",
      "watch paths",
      "commit statuses",
    ],
    settings: [
      {
        label: "Repository",
        words: [
          "github gitlab gitea forgejo",
          "deploys from",
          "branch",
          "tag",
          "webhook",
          "token",
          "last push",
        ],
      },
      { label: "Image", edit: "image", words: ["docker"] },
      { label: "Dockerfile", edit: "dockerfile_path" },
      { label: "Build command", edit: "build_command" },
      { label: "Previews", words: ["pull requests"] },
    ],
  },
  {
    id: "running",
    label: "Running",
    words: [
      "port",
      "start command",
      "limits",
      "cpu",
      "memory",
      "volumes",
      "server",
    ],
    settings: [
      { label: "Port", edit: "port" },
      { label: "Start command", edit: "start_command" },
      { label: "CPU", edit: "cpus", words: ["limits"] },
      { label: "Memory", edit: "memory_mb", words: ["limits", "ram"] },
      { label: "Volumes", words: ["disk", "mount"] },
    ],
  },
  {
    id: "deploys",
    label: "Deploys",
    words: ["downtime", "before it goes live", "migrations", "release command"],
    settings: [
      {
        label: "Before it goes live",
        edit: "pre_deploy_command",
        words: ["migrations", "release command", "pre-deploy"],
      },
    ],
  },
  {
    id: "health",
    label: "Health and uptime",
    words: ["health check", "uptime", "checks while running", "restarts"],
    settings: [
      { label: "Health check", edit: "health_check_path", words: ["path"] },
    ],
  },
  {
    id: "domains",
    label: "Domains",
    words: [
      "domain",
      "hostname",
      "dns",
      "certificate",
      "access",
      "security headers",
      "hsts",
    ],
  },
  {
    id: "analytics",
    label: "Analytics",
    words: [
      "analytics",
      "visits",
      "visitors",
      "site",
      "script",
      "move history",
    ],
  },
  {
    id: "backups",
    label: "Backups",
    words: ["backup", "restore", "snapshot", "point in time"],
    stateful: true,
  },
  {
    id: "archive",
    label: "Archive",
    words: ["archive", "delete", "remove service"],
  },
] as const satisfies readonly Section[];
