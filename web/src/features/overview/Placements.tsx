import { Link } from "@tanstack/react-router";
import { useUnpinPlacement } from "../../data/mutations";
import {
  usePlacements,
  useProjectOverview,
  useSeesPlatform,
} from "../../data/queries";
import type { EnvironmentKind } from "../../data/types";
import { Act, ErrorText, Long, Panel } from "../../ui/kit";
import { kindLabel } from "../../ui/status";

const kinds: EnvironmentKind[] = ["production", "non_production"];

/**
 * Which server each kind of the project's environments lives on: Project
 * settings › New environments (operators). A kind
 * may still be pinned to a server from before organizations said where each
 * environment runs; operators can end that.
 */
export function Placements({ project }: { project: string }) {
  const placements = usePlacements(project);
  const { environments } = useProjectOverview(project);
  const operator = useSeesPlatform();
  return (
    <section aria-labelledby="placement-kinds" className="min-w-0">
      <p id="placement-kinds" className="mb-1.5 text-mut">
        the server each kind of environment goes to
      </p>
      <Panel>
        <table>
          <thead>
            <tr>
              <th>Kind</th>
              <th>Server</th>
              <th>Environments</th>
              <th>How</th>
            </tr>
          </thead>
          <tbody>
            {kinds.map((kind) => {
              const placed = placements.find((p) => p.kind === kind);
              const envs = environments
                .filter((e) => e.environment.kind === kind)
                .map((e) => e.environment.name);
              return (
                <tr key={kind}>
                  <td className="max-sm:whitespace-normal">
                    {kindLabel[kind]}
                  </td>
                  <td className="font-mono">
                    {placed ? (
                      operator ? (
                        <Link
                          to="/console/servers/$server"
                          params={{ server: placed.server }}
                        >
                          {placed.server}
                        </Link>
                      ) : (
                        placed.server
                      )
                    ) : (
                      <span className="font-sans text-mut">not placed yet</span>
                    )}
                  </td>
                  <td className="font-mono">
                    <Long className="max-w-[clamp(160px,30vw,420px)]">
                      {envs.join(", ") || (
                        <span className="font-sans text-mut">none</span>
                      )}
                    </Long>
                  </td>
                  <td className="w-full whitespace-normal text-mut">
                    {placed ? (
                      !placed.pinned ? (
                        "chosen automatically"
                      ) : operator ? (
                        <Unpin project={project} kind={kind} />
                      ) : (
                        "pinned by an operator"
                      )
                    ) : (
                      "The first one goes to one of its environment's servers."
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </Panel>
    </section>
  );
}

function Unpin({ project, kind }: { project: string; kind: EnvironmentKind }) {
  const unpin = useUnpinPlacement();
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <span>pinned by an operator</span>
      <Act
        small
        cli={`dock project unpin ${project} --kind ${kindLabel[kind]}`}
        disabled={unpin.isPending}
        onClick={() => unpin.mutate({ project, kind })}
      >
        Unpin
      </Act>
      <ErrorText error={unpin.error} />
    </span>
  );
}
