import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { api, body } from "../../api/client";
import { useAction } from "../../data/mutations";
import { keys, useOrgAdmin } from "../../data/queries";
import type { Project } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Confirm, MoreItem, MoreMenu, MoreSeparator } from "../../ui/kit";
import { notify } from "../../ui/notice";

const RenameProject = lazy(() => import("./RenameProject"));

const useDeleteProject = (project: Project) =>
  useAction(
    () =>
      body(
        api.DELETE("/api/v1/projects/{project}", {
          params: { path: { project: project.name } },
          body: { confirm: project.name, id: project.id },
        }),
      ),
    () => [],
  );

/**
 * An archived project's `···` menu: Rename and Delete permanently (ADR
 * 0078). onDeleted runs once it is gone (leaving its page), then its
 * cached pages are dropped.
 */
export function ArchivedActions({
  project,
  onDeleted,
}: {
  project: Project;
  onDeleted?: () => Promise<void>;
}) {
  const client = useQueryClient();
  const allowed = useOrgAdmin();
  const remove = useDeleteProject(project);
  const [renaming, setRenaming] = useState(false);
  const [deleting, setDeleting] = useState(false);
  if (!allowed) return null;
  const cli = `dock project delete ${project.name} --confirm ${project.name}`;
  return (
    <span className="inline-flex">
      <MoreMenu label={`Actions for ${project.name}`}>
        {(close) => (
          <>
            <MoreItem
              close={close}
              cli={`dock project rename ${project.name} <name>`}
              onClick={() => setRenaming(true)}
            >
              Rename
            </MoreItem>
            <MoreSeparator />
            <MoreItem
              close={close}
              danger
              cli={cli}
              onClick={() => setDeleting(true)}
            >
              Delete permanently
            </MoreItem>
          </>
        )}
      </MoreMenu>
      {renaming && (
        <Suspense fallback={null}>
          <RenameProject project={project} onClose={() => setRenaming(false)} />
        </Suspense>
      )}
      {deleting && (
        <Confirm
          danger
          action={`Delete ${project.name}`}
          title={`Delete ${project.name} permanently?`}
          typed={project.name}
          cli={cli}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() =>
            remove.mutate(undefined, {
              onSuccess: async (done) => {
                setDeleting(false);
                notify(`Deleted ${done.project}`);
                for (const note of done.notes ?? []) notify(note, "info");
                await onDeleted?.();
                client.removeQueries({ queryKey: keys.project(project.name) });
                client.removeQueries({
                  predicate: ({ queryKey: [root, filter] }) =>
                    root === "audit" &&
                    typeof filter === "object" &&
                    filter !== null &&
                    "project" in filter &&
                    filter.project === project.name,
                });
                await client.invalidateQueries({ queryKey: keys.projects });
              },
            })
          }
          onCancel={() => {
            if (!remove.isPending) remove.reset();
            setDeleting(false);
          }}
        >
          Its volumes, containers, releases, variables, domains, logs and
          analytics are deleted from its servers and from Dock, and the name{" "}
          <b>{project.name}</b> is free again. Its backups stay in their
          repository. Its activity stays. This can't be undone.
        </Confirm>
      )}
    </span>
  );
}

/** ArchivedActions on the project's own page: once deleted, go to the org. */
export function ArchivedPageActions({ project }: { project: Project }) {
  const org = useOrg();
  const navigate = useNavigate();
  return (
    <ArchivedActions
      project={project}
      onDeleted={() => navigate({ to: "/$org", params: { org } })}
    />
  );
}
