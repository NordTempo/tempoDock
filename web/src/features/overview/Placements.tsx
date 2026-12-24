import { Link } from "@tanstack/react-router";
import { useUnpinPlacement } from "../../data/mutations";
import { useIsOperator, usePlacements } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { Act, ErrorText, Panel } from "../../ui/kit";
import { environmentLabel } from "../servers/runs";

/**
 * The environments a project keeps on a server, whatever its organization
 * says: Project settings › New environments (operators). Pins, and what an
 * update left in place; an operator ends them.
 */
export function Placements({ project }: { project: string }) {
  const placements = usePlacements(project);
  const operator = useIsOperator();
  const org = useOrg();
  const unpin = useUnpinPlacement();
  return (
    <div className="flex min-w-0 flex-col items-start gap-2">
      <p>
        {placements.length === 0
          ? "They go"
          : "These keep to a server. Others go"}{" "}
        where the{" "}
        <Link to="/$org/settings/environments" params={{ org }} className="lnk">
          organization's environments
        </Link>{" "}
        run.
      </p>
      {placements.length > 0 && (
        <Panel>
          <table>
            <thead>
              <tr>
                <th>Environment</th>
                <th>Server</th>
                <th aria-hidden />
              </tr>
            </thead>
            <tbody>
              {placements.map(({ environment, server }) => (
                <tr key={environment}>
                  <td className="font-mono">{environmentLabel(environment)}</td>
                  <td className="font-mono">
                    <Link to="/console/servers/$server" params={{ server }}>
                      {server}
                    </Link>
                  </td>
                  <td className="w-full text-right">
                    {operator && (
                      <Act
                        small
                        cli={`dock project unpin ${project} ${environment}`}
                        disabled={unpin.isPending}
                        onClick={() => unpin.mutate({ project, environment })}
                      >
                        Unpin
                      </Act>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
      )}
      <ErrorText error={unpin.error} />
    </div>
  );
}
