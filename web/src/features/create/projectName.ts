import { useQuery } from "@tanstack/react-query";
import { queries, useIsAdmin, useProjects } from "../../data/queries";
import { nameProblem } from "./form";

/**
 * What is wrong with a project's new name, as nameProblem says it, or that
 * an archived project holds it. `own` is the project that may have it: the
 * one being renamed, or one this dialog just created.
 */
export function useProjectNameProblem(name: string, own?: number) {
  const admin = useIsAdmin();
  const live = useProjects().filter((p) => p.id !== own);
  const archived = useQuery(queries.archivedProjects()).data;
  if (archived?.some((p) => p.name === name && p.id !== own)) {
    return `An archived project is named ${name}. Pick another name, or ${
      admin
        ? "delete that one for good in Settings, Archived projects."
        : "ask an admin to delete that one for good."
    }`;
  }
  return nameProblem(
    "project",
    name,
    live.map((p) => p.name),
  );
}
