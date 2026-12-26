import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { queries, useIsAdmin } from "../../data/queries";
import type { EnvRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { plural } from "../../ui/format";
import { Button } from "../../ui/kit";
import { openCreate } from "../create/open";
import { ArchiveConfirm } from "../overview/ProjectSettings";
import { heldFor } from "./data";
import { isMoving, leaves, type ServiceMove } from "./serviceMove";

/**
 * A line over an environment's services about the move of services out of
 * it or into it: that it runs, or how it ended, for an hour after.
 */
export function ServiceMoveStrip({
  env,
  move: m,
}: {
  env: EnvRef;
  move: ServiceMove;
}) {
  const org = useOrg();
  const out = leaves(m, env);
  const other = (out ? m.to_project : m.project) || "another project";
  const count = m.services?.length ?? 0;
  const services = plural(count, "service");
  const held = heldFor({
    downtime_from: m.held_from,
    downtime_to: m.held_to,
  });
  const waited = held && ` Requests waited ${held}.`;
  if (m.status === "rolling_back" || m.status === "failed") {
    if (!out) return null;
    return (
      <Strip>
        <span>
          <span aria-hidden className="text-warn-text">
            ▲
          </span>{" "}
          Moving {services} to <b>{other}</b> failed: {m.error}
        </span>
        <span className="text-mut">
          {isMoving(m) ? "going back" : "everything is as it was"}
        </span>
      </Strip>
    );
  }
  if (isMoving(m))
    return (
      <Strip>
        <span>
          Moving {services} {out ? "to" : "here from"} <b>{other}</b>
        </span>
        {out && (
          <span className="text-mut">
            {count > 1 ? "if one fails, all are" : "if it fails, it is"} back
            here
          </span>
        )}
      </Strip>
    );
  if (!out) return <Arrived env={env} move={m} waited={waited} />;
  return (
    <Strip>
      <span>
        {services} moved to <b>{other}</b>.{waited}
      </span>
      <Left move={m} />
      {m.to_project && (
        <Link
          to="/$org/$project"
          params={{ org, project: m.to_project }}
          className="btn sm ml-auto no-underline"
        >
          Open {m.to_project}
        </Link>
      )}
    </Strip>
  );
}

/** Where services came to: what is left to do about it. */
function Arrived({
  env,
  move: m,
  waited,
}: {
  env: EnvRef;
  move: ServiceMove;
  waited: string;
}) {
  const admin = useIsAdmin();
  const [archiving, setArchiving] = useState(false);
  const left = useQuery({
    ...queries.overview(m.project),
    enabled: admin && !!m.project,
  }).data;
  const empty =
    !!left &&
    !left.project.archived_at &&
    left.environments.every(
      (e) => e.services.length === 0 && e.databases.length === 0,
    );
  const names = Object.fromEntries(
    (m.services ?? []).map((s) => [s.name, s.service]),
  );
  return (
    <Strip>
      <span>
        {plural(m.services?.length ?? 0, "service")} came from{" "}
        <b>{m.project || "another project"}</b>.{waited}
      </span>
      <Left move={m} />
      {admin && m.project && (
        <span className="ml-auto flex flex-wrap gap-2">
          {empty && (
            <Button small onClick={() => setArchiving(true)}>
              Archive {m.project}, it is empty
            </Button>
          )}
          {m.status === "succeeded" && left && !left.project.archived_at && (
            <Button
              small
              onClick={() =>
                openCreate({
                  kind: "move",
                  env,
                  services: Object.keys(names),
                  to: m.project,
                  environment: m.environment,
                  names,
                })
              }
            >
              Move back
            </Button>
          )}
        </span>
      )}
      {archiving && (
        <ArchiveConfirm
          project={m.project}
          onArchived={() => setArchiving(false)}
          onClose={() => setArchiving(false)}
        />
      )}
    </Strip>
  );
}

/** What the cleanup after a move can't do yet. */
const Left = ({ move: m }: { move: ServiceMove }) =>
  m.error && (
    <span>
      <span aria-hidden className="text-warn-text">
        ▲
      </span>{" "}
      Trying the cleanup again: {m.error}. Deploys here wait until it is done.
    </span>
  );

const Strip = ({ children }: { children: ReactNode }) => (
  <div
    role="status"
    className="flex min-h-[40px] flex-wrap items-center gap-x-4 gap-y-1.5 border-t border-soft py-1.5 [&_b]:font-semibold"
  >
    {children}
  </div>
);
