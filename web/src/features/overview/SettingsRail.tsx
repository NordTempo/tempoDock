import { Link } from "@tanstack/react-router";
import { useProjectOverview } from "../../data/queries";
import { useOrg } from "../../shell/location";

/**
 * The column beside a project's Settings: the project itself (what
 * applies to every environment), then each environment, then its
 * previews. It picks whose settings show (?env=, none for the
 * project's own). The same shape as the organization's settings column.
 */
export function SettingsRail({ project }: { project: string }) {
  const org = useOrg();
  const { environments } = useProjectOverview(project);
  const groups = [
    {
      label: "Environments",
      envs: environments.filter((e) => !e.environment.preview),
    },
    {
      label: "Previews",
      envs: environments.filter((e) => e.environment.preview),
    },
  ];
  const active = { includeSearch: true, explicitUndefined: true };
  return (
    <nav
      aria-label={`${project} settings`}
      className="flex gap-1 overflow-x-auto border-b border-line px-3 py-2 md:sticky md:top-(--shell-top) md:block md:max-h-[calc(100vh-var(--shell-top))] md:self-start md:w-[220px] md:shrink-0 md:overflow-y-auto md:border-r md:border-b-0 md:py-4"
    >
      <div className="flex gap-1 md:mb-3 md:block">
        <div className="hidden px-2 pb-1 text-xs font-semibold text-sec md:block">
          Project
        </div>
        <Link
          to="/$org/$project/settings"
          params={{ org, project }}
          search={{ env: undefined }}
          activeOptions={active}
          className="nav-row whitespace-nowrap"
        >
          <span className="flex-1 font-mono">{project}</span>
        </Link>
      </div>
      {groups.map(
        (g) =>
          g.envs.length > 0 && (
            <div key={g.label} className="flex gap-1 md:mb-3 md:block">
              <div className="hidden px-2 pb-1 text-xs font-semibold text-sec md:block">
                {g.label}
              </div>
              {g.envs.map(({ environment: e, pending_changes }) => (
                <Link
                  key={e.name}
                  to="/$org/$project/settings"
                  params={{ org, project }}
                  search={{ env: e.name }}
                  activeOptions={active}
                  className="nav-row whitespace-nowrap"
                >
                  <span className="flex-1 font-mono">{e.name}</span>
                  {pending_changes > 0 && (
                    <span
                      className="text-warn"
                      role="img"
                      aria-label=", changes waiting to apply"
                      title="Changes waiting to apply"
                    >
                      <span className="dot" />
                    </span>
                  )}
                </Link>
              ))}
            </div>
          ),
      )}
    </nav>
  );
}
