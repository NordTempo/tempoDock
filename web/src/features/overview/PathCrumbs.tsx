import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { useProjects } from "../../data/queries";
import type { Environment } from "../../data/types";
import { ToneDot } from "../../shell/context";
import { useOrg } from "../../shell/location";
import { LockMark, lockHolds, menuItem } from "../../ui/kit";
import { Crumb } from "../../ui/PathBar";
import type { Tone } from "../../ui/status";

/** The arrow after a project's name in the path: the organization's other projects. */
export function ProjectSwitch({ project }: { project: string }) {
  const org = useOrg();
  const projects = useProjects();
  if (projects.length < 2) return null;
  return (
    <Crumb label={`Project: ${project}`}>
      {(close) =>
        projects.map(({ name }) => (
          <Link
            key={name}
            to="/$org/$project"
            params={{ org, project: name }}
            role="menuitem"
            aria-current={name === project ? "page" : undefined}
            onClick={close}
            className={menuItem}
          >
            {name}
          </Link>
        ))
      }
    </Crumb>
  );
}

/** What EnvironmentSwitch hands each row of its menu; spread it on a Link. */
export type EnvironmentRow = {
  key: number;
  role: "menuitem";
  "aria-current": "page" | undefined;
  onClick: () => void;
  className: string;
  children: ReactNode;
};

/**
 * The environment in the path: the one in view, and a menu of the others,
 * previews last with their pull requests. A dot by the name says another
 * one has trouble (`tones`). `row` draws a row as a link to the page to
 * open there. Just the name when there is no other.
 */
export function EnvironmentSwitch({
  environments,
  picked,
  tones,
  row,
}: {
  environments: readonly Environment[];
  picked: string;
  tones: ReadonlyMap<string, Tone>;
  row: (environment: Environment, props: EnvironmentRow) => ReactNode;
}) {
  const sorted = [
    ...environments.filter((e) => !e.preview),
    ...environments.filter((e) => e.preview),
  ];
  const here = environments.find((e) => e.name === picked);
  const elsewhere = sorted.flatMap((e) =>
    e.name === picked ? [] : (tones.get(e.name) ?? []),
  );
  if (environments.length < 2)
    return (
      <span className="px-1.5">
        {picked} <LockMark lock={here?.lock} />
      </span>
    );
  return (
    <Crumb
      label={[
        `Environment: ${picked}`,
        here?.lock && lockHolds(here.lock) && "locked",
        elsewhere.length > 0 && "another needs a look",
      ]
        .filter(Boolean)
        .join(", ")}
      text={picked}
      after={
        <>
          <LockMark lock={here?.lock} />
          <ToneDot tone={elsewhere.includes("fail") ? "fail" : elsewhere[0]} />
        </>
      }
    >
      {(close) =>
        sorted.map((e) =>
          row(e, {
            key: e.id,
            role: "menuitem",
            "aria-current": e.name === picked ? "page" : undefined,
            onClick: close,
            className: menuItem,
            children: (
              <>
                <span className="min-w-0 flex-1 truncate">{e.name}</span>
                {e.preview && (
                  <span className="font-mono text-2xs text-info">
                    PR #{e.preview.number}
                  </span>
                )}
                <LockMark lock={e.lock} />
                <ToneDot tone={tones.get(e.name)} />
              </>
            ),
          }),
        )
      }
    </Crumb>
  );
}
