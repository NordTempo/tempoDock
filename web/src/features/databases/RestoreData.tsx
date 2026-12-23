import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useRestoreBackup } from "../../data/mutations";
import { queries } from "../../data/queries";
import { clock, day } from "../../ui/format";
import { Confirm } from "../../ui/kit";
import { notify } from "../../ui/notice";
import { restorable } from "../backups/points";
import { Field, Fields } from "../create/form";
import type { DatabaseConnection } from "./list";

/**
 * Asks which backup one database of a shared one goes back to, and names
 * the projects that get its data: all that use it, not only the one asked
 * from.
 */
export function RestoreData({
  database,
  environment,
  data,
  since,
  users,
  onClose,
}: {
  database: string;
  environment: string;
  /** The database inside the shared one. */
  data: string;
  /** When that database was made: earlier backups don't hold it. */
  since: string;
  /** The connections to it. */
  users: readonly DatabaseConnection[];
  onClose: () => void;
}) {
  const ref = { project: database, environment, service: database };
  const { data: backups, error } = useQuery(queries.backups(ref));
  const restore = useRestoreBackup();
  const [picked, setPicked] = useState<string>();
  const from = restorable(backups?.runs ?? []).filter(
    (r) => Date.parse(r.started_at) >= Date.parse(since),
  );
  const snapshot = picked ?? from[0]?.snapshot;
  const names = [
    ...new Set(
      users.map((c) =>
        c.environment === environment
          ? c.project
          : `${c.project} ${c.environment}`,
      ),
    ),
  ];
  return (
    <Confirm
      title={`Restore ${data} from a backup?`}
      action="Restore"
      cli={
        snapshot &&
        `dock backup restore ${database} -p ${database} -e ${environment} --snapshot ${snapshot.slice(0, 8)} --database ${data}`
      }
      danger
      pending={restore.isPending || !snapshot}
      error={restore.error ?? error}
      onConfirm={() => {
        if (snapshot)
          restore.mutate(
            { ref, snapshot, database: data },
            {
              onSuccess: () => {
                notify(`Restoring ${data}. Backups shows when it is done.`);
                onClose();
              },
            },
          );
      }}
      onCancel={onClose}
    >
      {backups && !snapshot ? (
        `${database} has no backup of ${data} yet.`
      ) : (
        <div className="flex flex-col gap-3">
          <Fields>
            <Field label="Backup">
              <select
                className="h-[31px] w-full min-w-0"
                value={snapshot ?? ""}
                onChange={(e) => setPicked(e.target.value)}
              >
                {from.map((r) => (
                  <option key={r.id} value={r.snapshot}>
                    {day(r.started_at)} {clock(r.started_at)}
                  </option>
                ))}
              </select>
            </Field>
          </Fields>
          <p>
            <b>
              {names.join(" and ")}{" "}
              {names.length > 1 ? "lose the" : "loses the"} database for a
              moment, then {names.length > 1 ? "use" : "uses"} the restored
              data.
            </b>{" "}
            What it holds now is kept in {database}, not used by anyone.
          </p>
        </div>
      )}
    </Confirm>
  );
}
