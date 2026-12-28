import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ComponentProps, ReactNode } from "react";
import { queries } from "../../data/queries";
import type { ServiceLink } from "../../data/types";
import { useOrg } from "../../shell/location";
import { ago } from "../../ui/format";
import { Icon, type IconName } from "../../ui/icons";
import { Glyph } from "../../ui/kit";
import { containerState, toneText } from "../../ui/status";
import { chain, type Drawn, type HomeProject, smallMap } from "./home";
import { serviceIcon, toMapService } from "./MapDrawing";
import type { MapPoint } from "./mapLayout";

const none: ServiceLink[] = [];

/** Pixels from one row of a card's map to the next. */
const rowHeight = 28;
/** Where a line crosses a row: on a whole pixel, so it's sharp. */
const middle = rowHeight / 2 + 0.5;

/**
 * Every project as a card with a small map of its services, joined into
 * one grid: neighbours share a hairline.
 */
export function ProjectCards({ projects }: { projects: HomeProject[] }) {
  return (
    <div className="isolate grid grid-cols-[repeat(auto-fill,minmax(min(265px,100%),1fr))] pt-px pl-px">
      {projects.map((p) => (
        <section
          key={p.overview.project.id}
          aria-label={p.name}
          className="relative -mt-px -ml-px flex min-w-0 flex-col gap-[10px] border border-line px-[16px] py-[14px] hover:bg-panel"
        >
          <Name project={p} />
          <CardMap project={p} />
          <div className="mt-auto flex justify-between gap-[14px] pt-[12px] text-ctl text-mut">
            <span className="truncate">{p.address?.hostname}</span>
            <When project={p} />
          </div>
        </section>
      ))}
    </div>
  );
}

/** Every project as a row: its name, address and services on one line. */
export function ProjectLines({ projects }: { projects: HomeProject[] }) {
  return (
    <div className="isolate border-b border-line">
      {projects.map((p) => (
        <section
          key={p.overview.project.id}
          aria-label={p.name}
          className="relative grid min-h-[44px] grid-cols-[minmax(0,1fr)_auto] items-center gap-x-[22px] gap-y-[3px] border-t border-line hover:bg-panel max-sm:py-[8px] sm:grid-cols-[170px_minmax(0,1fr)_auto]"
        >
          <Name project={p} />
          <div className="max-sm:order-1 max-sm:col-span-2">
            <Chain project={p} />
          </div>
          <span className="text-mut">
            <When project={p} />
          </span>
        </section>
      ))}
    </div>
  );
}

/** A project's status mark and its name, whose link covers the rest of the card or row. */
function Name({ project: p }: { project: HomeProject }) {
  const org = useOrg();
  return (
    <div className="flex min-w-0 items-center gap-[8px]">
      <Mark project={p} />
      <Link
        to="/$org/$project"
        params={{ org, project: p.name }}
        className="block truncate text-sm font-semibold no-underline after:absolute after:inset-0 after:outline-info after:content-[''] focus-visible:outline-none focus-visible:after:outline-2 focus-visible:after:-outline-offset-2"
      >
        {p.name}
      </Link>
    </div>
  );
}

const markBox =
  "flex h-[20px] w-[12px] flex-none items-center justify-center text-[12px]";

/**
 * A dot, or ▲ when the project needs someone: a link to what says more,
 * which shows the reasons while it's pointed at or focused.
 */
function Mark({ project: p }: { project: HomeProject }) {
  const org = useOrg();
  if (p.needs.length === 0) {
    const states =
      p.environment?.services.map((s) => containerState(s.service)) ?? [];
    const state = states.find((s) => s.tone === "ok") ?? states[0];
    return (
      <span
        className={`${markBox} ${state ? toneText[state.tone] : "text-mut"}`}
      >
        <Glyph char={state?.glyph ?? "○"} />
        <span className="sr-only">{state?.label ?? "nothing running"}</span>
      </span>
    );
  }
  const look = `${markBox} peer relative z-10 text-warn no-underline before:absolute before:-inset-x-[8px] before:-inset-y-[6px] before:content-['']`;
  const label = (
    <>
      <Glyph char="▲" />
      <span className="sr-only">Needs you: {p.needs.join(". ")}</span>
    </>
  );
  return (
    <>
      {p.failing ? (
        <Link
          to="/$org/$project/$environment/$service"
          params={{ org, ...p.failing }}
          className={look}
        >
          {label}
        </Link>
      ) : (
        <Link to="/$org/inbox" params={{ org }} className={look}>
          {label}
        </Link>
      )}
      <span
        aria-hidden
        className="absolute top-[40px] left-[10px] z-20 hidden w-max max-w-[min(420px,calc(100%-20px))] rounded-ctl border border-edge bg-page px-[11px] py-[7px] text-ctl wrap-anywhere peer-hover:block peer-focus-visible:block"
      >
        {p.needs.map((text) => (
          <span key={text} className="block">
            {text}
          </span>
        ))}
      </span>
    </>
  );
}

/** When the project last deployed, or that it is deploying now. */
function When({ project: p }: { project: HomeProject }) {
  const at = p.last > 0 ? new Date(p.last) : undefined;
  return (
    <span className="flex-none whitespace-nowrap">
      {p.deploying ? (
        <span className="text-fg">deploying</span>
      ) : at ? (
        ago(at.toISOString())
      ) : p.environment?.services.length ? (
        "never deployed"
      ) : null}
    </span>
  );
}

/**
 * What uses what in the environment a project shows: nothing while it
 * loads, with one service, or for someone who can't list variables.
 */
function useLinks({ name, environment }: HomeProject) {
  const { data } = useQuery({
    ...queries.serviceLinks({
      project: name,
      environment: environment?.environment.name ?? "",
    }),
    enabled: (environment?.services.length ?? 0) > 1,
    retry: false,
    retryOnMount: false,
  });
  return data ?? none;
}

/** What the drawings need of a project's services. */
function useDrawn(p: HomeProject) {
  const links = useLinks(p);
  const views = p.environment?.services;
  const drawn: Drawn = {
    links,
    services: views?.map(toMapService) ?? [],
    trouble: p.trouble,
    site: p.address?.service,
  };
  return {
    drawn,
    uses: (name: string) =>
      links.filter((l) => l.from === name).map((l) => l.to),
    icon: (name: string): IconName => {
      const s = views?.find((v) => v.service.name === name);
      return s ? serviceIcon(s, links) : "box";
    },
  };
}

/** A link to a service: its icon and name, amber when it's in trouble. */
function Service({
  project: { name: project, environment },
  name,
  icon,
  trouble,
  uses,
}: {
  project: HomeProject;
  name: string;
  icon: IconName;
  trouble: boolean;
  /** What it uses, which a line shows and a screen reader hears. */
  uses: readonly string[];
}) {
  const org = useOrg();
  return (
    <Link
      to="/$org/$project/$environment/$service"
      params={{
        org,
        project,
        environment: environment?.environment.name ?? "",
        service: name,
      }}
      className={`relative z-10 flex h-[28px] min-w-0 items-center gap-[8px] no-underline before:absolute before:inset-y-0 before:-inset-x-[8px] before:content-[''] hover:underline ${trouble ? "text-warn" : ""}`}
    >
      <Icon name={icon} size={15} />
      <span className="truncate">{name}</span>
      <span className="sr-only">
        {trouble && ", needs you"}
        {uses.length > 0 && `, uses ${uses.join(" and ")}`}
      </span>
    </Link>
  );
}

/** Why a project has no services to draw. */
function Empty({ project: p }: { project: HomeProject }) {
  return (
    <p className="flex h-[28px] items-center text-mut">
      {p.environment ? "No services yet" : "No environments yet"}
    </p>
  );
}

/** A level line as wide as its place, on the pixel the curves end on. */
const Rule = ({ className, style }: ComponentProps<"svg">) => (
  <svg
    aria-hidden="true"
    height={rowHeight}
    className={`w-0 min-w-0 flex-1 stroke-field ${className ?? ""}`}
    style={style}
  >
    <path d={`M0 ${middle}H9999`} />
  </svg>
);

/**
 * A card's map: names in columns, the last one against the right edge,
 * and a line from each to what it uses. The lines stretch with the card,
 * so nothing is measured.
 */
function CardMap({ project: p }: { project: HomeProject }) {
  const { drawn, icon, uses } = useDrawn(p);
  const { layout, more } = smallMap(drawn);
  if (drawn.services.length === 0) return <Empty project={p} />;
  const { places, lines, rows } = layout;
  const end =
    more > 0 ? 1 : Math.max(...[...places.values()].map((at) => at.column));
  const top = (row: number) => Math.round(row * rowHeight);
  const starts = new Set(lines.map((l) => l.from));
  const ends = new Set(lines.map((l) => l.to));
  const height = rows * rowHeight;
  const leftToRight = [...places].sort(
    ([, a], [, b]) => a.column - b.column || a.row - b.row,
  );

  const cell = (name: string, at: MapPoint, content: ReactNode) => (
    <div
      key={name}
      className={`row-start-1 flex min-w-0 items-center self-start ${at.column === 0 ? "" : at.column === end ? "justify-end" : "pl-[10px]"}`}
      style={{
        gridColumn: at.column * 2 + 1,
        marginTop: top(at.row),
        height: rowHeight,
      }}
    >
      {at.column === end && ends.has(name) && <Rule className="mr-[10px]" />}
      {content}
      {at.column < end && starts.has(name) && <Rule className="ml-[10px]" />}
    </div>
  );

  return (
    <div
      className="grid"
      style={{
        height,
        gridTemplateColumns: Array(end + 1)
          .fill("minmax(0, auto)")
          .join(" minmax(16px, 1fr) "),
      }}
    >
      {leftToRight.map(([name, at]) =>
        cell(
          name,
          at,
          <Service
            project={p}
            name={name}
            icon={icon(name)}
            trouble={p.trouble.has(name)}
            uses={uses(name)}
          />,
        ),
      )}
      {more > 0 &&
        cell(
          "",
          { column: 1, row: (rows - 1) / 2 },
          <span className="whitespace-nowrap text-mut">{more} more</span>,
        )}
      {lines.flatMap(({ link, points }) =>
        points.slice(1, -1).map((at) => (
          <Rule
            key={`${link} ${at.column}`}
            className="row-start-1 min-w-full self-start"
            style={{
              gridColumn: at.column * 2 + 1,
              marginTop: top(at.row),
            }}
          />
        )),
      )}
      {lines.flatMap(({ link, points }) =>
        points.slice(1).map((to, i) => {
          const from = points[i] ?? to;
          const [y1, y2] = [from, to].map((at) => top(at.row) + middle);
          return (
            <svg
              key={`${link} ${from.column}`}
              aria-hidden="true"
              viewBox={`0 0 100 ${height}`}
              preserveAspectRatio="none"
              className="row-start-1 w-full fill-none stroke-field"
              style={{ gridColumn: from.column * 2 + 2, height }}
            >
              <path
                d={`M0 ${y1}C50 ${y1} 50 ${y2} 100 ${y2}`}
                vectorEffect="non-scaling-stroke"
              />
            </svg>
          );
        }),
      )}
    </div>
  );
}

/** A row's address and services, a line between those that are linked. */
function Chain({ project: p }: { project: HomeProject }) {
  const { drawn, icon, uses } = useDrawn(p);
  const { names, more } = chain(drawn);
  if (drawn.services.length === 0) return <Empty project={p} />;
  return (
    <div className="flex min-h-[28px] min-w-0 items-center gap-[10px]">
      {p.address && (
        <span className="max-w-[320px] truncate text-mut max-sm:hidden">
          {p.address.hostname}
        </span>
      )}
      {names.map(({ name, joined }, i) => (
        <span key={name} className="contents">
          {joined && (
            <Rule
              className={`max-w-[56px] min-w-[14px] ${i === 0 ? "max-sm:hidden" : ""}`}
            />
          )}
          <Service
            project={p}
            name={name}
            icon={icon(name)}
            trouble={p.trouble.has(name)}
            uses={uses(name)}
          />
        </span>
      ))}
      {more > 0 && (
        <span className="whitespace-nowrap text-mut">{more} more</span>
      )}
    </div>
  );
}
