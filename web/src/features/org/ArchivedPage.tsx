import { useQuery } from "@tanstack/react-query";
import { queries, useIsAdmin } from "../../data/queries";
import { ago } from "../../ui/format";
import { ErrorText, Page, Panel } from "../../ui/kit";
import { ArchivedActions } from "../overview/ArchivedActions";
import { OrgSettingsBar } from "./SettingsBar";

/**
 * Settings › Archived projects (`dock project list --all`): each with
 * Rename and Delete permanently (ADR 0078), the way to free an archived
 * project's name. Moved here from the project tree's foot, so archived
 * projects have one home. Admins only; the API refuses everyone else.
 */
export function ArchivedPage() {
  const admin = useIsAdmin();
  const archived = useQuery({
    ...queries.archivedProjects(),
    enabled: admin,
  });
  return (
    <>
      <OrgSettingsBar />
      <Page>
        {!admin ? (
          <p className="text-mut">
            Only an admin of the organization can see archived projects.
          </p>
        ) : archived.error ? (
          <ErrorText error={archived.error} />
        ) : !archived.data ? (
          <p className="text-mut">Loading.</p>
        ) : archived.data.length === 0 ? (
          <p className="text-mut">
            None. Archiving a project (its Settings tab) stops its services and
            keeps its volumes and history; it shows up here.
          </p>
        ) : (
          <Panel>
            <table>
              <thead>
                <tr>
                  <th>Project</th>
                  <th className="max-sm:hidden">Archived</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {archived.data.map((p) => (
                  <tr key={p.id}>
                    <td className="py-2.5 font-mono max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
                      {p.name}
                      {p.archived_at && (
                        <span className="block font-sans text-2xs text-mut sm:hidden">
                          archived {ago(p.archived_at)}
                        </span>
                      )}
                    </td>
                    <td
                      className="py-2.5 text-mut max-sm:hidden"
                      title={p.archived_at}
                    >
                      {p.archived_at && ago(p.archived_at)}
                    </td>
                    <td className="py-1.5 sm:w-full">
                      <div className="flex justify-end">
                        <ArchivedActions project={p} />
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Panel>
        )}
      </Page>
    </>
  );
}
