import { useNavigate } from "@tanstack/react-router";
import { useProjects } from "../data/queries";
import { useOrg } from "./location";

/** The organization's views that ?project= narrows to one project. */
type ScopedView =
  | "/$org/errors"
  | "/$org/analytics"
  | "/$org/images"
  | "/$org/images/ignores"
  | "/$org/activity";

/** A scoped view's validateSearch: reads ?project=. */
export const projectSearch = (
  s: Record<string, unknown>,
): { project?: string } => ({
  project: typeof s.project === "string" && s.project ? s.project : undefined,
});

/** A scoped view's project filter, kept in ?project=. */
export function ProjectPicker({
  to,
  project,
}: {
  to: ScopedView;
  project: string | undefined;
}) {
  const navigate = useNavigate();
  const org = useOrg();
  const names = useProjects().map((p) => p.name);
  if (project && !names.includes(project)) names.push(project);
  if (names.length < 2) return null;
  return (
    <select
      aria-label="Project"
      value={project ?? ""}
      onChange={(e) =>
        navigate({
          to,
          params: { org },
          search: (s) => ({
            ...s,
            project: e.target.value || undefined,
            environment: undefined,
          }),
          replace: true,
        })
      }
      className="h-[28px]"
    >
      <option value="">All projects</option>
      {names.map((name) => (
        <option key={name}>{name}</option>
      ))}
    </select>
  );
}
