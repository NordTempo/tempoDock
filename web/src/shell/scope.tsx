import {
  Link,
  useMatches,
  useNavigate,
  useParams,
  useSearch,
} from "@tanstack/react-router";
import { useProjects } from "../data/queries";
import { useOrg } from "./location";

/** The organization's views that ?project= narrows to one project. */
export const scopedViews = [
  "/$org/errors",
  "/$org/analytics",
  "/$org/images",
  "/$org/activity",
] as const;

type ScopedView = (typeof scopedViews)[number];

const narrowed = [...scopedViews, "/$org/images/ignores"] as const;

export const isScoped = (to: string): to is ScopedView =>
  scopedViews.some((view) => view === to);

/** A scoped view's validateSearch: reads ?project=. */
export const projectSearch = (
  s: Record<string, unknown>,
): { project?: string } => ({
  project: typeof s.project === "string" && s.project ? s.project : undefined,
});

/**
 * The project the page is about, read from the address alone: the path's
 * on a project's pages, else ?project= on a scoped view and the pages
 * under it. Links to a scoped view pass it on, so the project follows
 * from page to page until ScopeChip's ✕ widens to every project. `here`
 * is the page itself when ?project= narrows it, `view` the scoped view it
 * belongs to.
 */
export function useProjectScope() {
  const inPath = useParams({ strict: false }).project;
  const inSearch = useSearch({ strict: false });
  const id = useMatches({ select: (ms) => ms.at(-1)?.routeId ?? "" });
  const view = scopedViews.find((v) => id.startsWith(`/_app${v}`));
  const here = narrowed.find((v) => id.replace(/\/$/, "") === `/_app${v}`);
  const project = inPath ?? (view && projectSearch(inSearch).project);
  if (!project) return;
  return { project, view, here };
}

/**
 * The project in the top bar, on its pages and on the views narrowed to
 * it: its name opens it, ✕ widens to every project. Small screens have
 * the view's own ProjectPicker instead.
 */
export function ScopeChip() {
  const org = useOrg();
  const scope = useProjectScope();
  if (!scope) return null;
  const { project, view, here } = scope;
  return (
    <span className="mr-1 hidden min-h-[28px] items-center rounded-ctl border border-edge lg:flex">
      <Link
        to="/$org/$project"
        params={{ org, project }}
        title={`Open ${project}`}
        className="flex min-h-[26px] items-center gap-1.5 pl-2.5 hover:underline"
      >
        <span className="max-w-[160px] truncate">{project}</span>
      </Link>
      <Link
        to={here ?? view ?? "/$org"}
        params={{ org }}
        search={(s) => ({
          ...(here ? s : {}),
          project: undefined,
          environment: undefined,
          service: undefined,
        })}
        aria-label="Every project"
        title="Every project"
        className="grid size-[26px] place-items-center text-mut hover:text-fg"
      >
        <span aria-hidden>✕</span>
      </Link>
    </span>
  );
}

/**
 * A scoped view's project filter. Wide screens hide it once a project is
 * picked: ScopeChip shows that one in the top bar, with the way out.
 */
export function ProjectPicker({
  to,
  project,
}: {
  to: (typeof narrowed)[number];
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
      className={`h-[28px] ${project ? "lg:hidden" : ""}`}
    >
      <option value="">All projects</option>
      {names.map((name) => (
        <option key={name}>{name}</option>
      ))}
    </select>
  );
}
