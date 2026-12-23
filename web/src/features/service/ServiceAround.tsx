import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { ApiError } from "../../api/client";
import { domainNeedsAttention } from "../../data/problems";
import {
  envPath,
  queries,
  serviceRef as refOf,
  useEnvironment,
  useService,
} from "../../data/queries";
import type { Domain, ServiceRef, ServiceView } from "../../data/types";
import { useOrg } from "../../shell/location";
import { isWildcard } from "../../ui/format";
import { Icon, type IconName } from "../../ui/icons";
import { Glyph } from "../../ui/kit";
import { serviceState } from "../../ui/status";
import { serviceIcon } from "../overview/MapDrawing";
import { type Around, around, curves, rowHeight, type Side } from "./around";

const columns = {
  both: "@md:grid-cols-[minmax(0,auto)_minmax(32px,1fr)_auto_minmax(32px,1fr)_minmax(0,auto)]",
  left: "@md:justify-start @md:grid-cols-[minmax(0,auto)_minmax(32px,200px)_auto]",
  right:
    "@md:justify-start @md:grid-cols-[auto_minmax(32px,200px)_minmax(0,auto)]",
};

/**
 * A service in the middle of what it's connected to: its domains and the
 * services that use it on the left, the ones it uses on the right.
 * Pointing at one names the variables between them. Where the drawing
 * doesn't fit it's two lists, with those variables in view. Nothing for a
 * service with no connections; someone who can't list variables sees its
 * domains alone.
 */
export function ServiceAround({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const view = useService(ref);
  const { services, databases } = useEnvironment(ref);
  const { data: links = [], error } = useQuery(
    queries.serviceLinks(envPath(ref)),
  );
  const { left, right, shared } = around(view, services, links, databases);
  const failed = error && !(error instanceof ApiError && error.status === 403);
  const rows = Math.max(left.rows.length, right.rows.length);
  if (rows === 0 && !shared && !failed) return null;
  const sides =
    left.rows.length === 0
      ? "right"
      : right.rows.length === 0
        ? "left"
        : "both";
  const icon = (s: ServiceView) => serviceIcon(s, links);
  const side = (title: string, of: Side) => (
    <Names serviceRef={ref} title={title} side={of} icon={icon} />
  );
  return (
    <section
      aria-label="Connections"
      className="@container flex min-w-0 flex-col justify-center gap-3 border-t border-soft py-3.5 @4xl:border-r @4xl:pr-7"
    >
      {rows > 0 && (
        <div className={`grid items-center gap-y-3 ${columns[sides]}`}>
          {sides !== "right" && (
            <>
              {side("Reached from", left)}
              <Lines from={left.rows.length} to={1} rows={rows} />
            </>
          )}
          <span className="flex min-w-0 items-center gap-2 px-2.5 font-semibold first:pl-0 @max-md:hidden">
            <Icon name={icon(view)} size={16} />
            <span className="max-w-[20ch] truncate">{ref.service}</span>
          </span>
          {sides !== "left" && (
            <>
              <Lines from={1} to={right.rows.length} rows={rows} />
              {side("Uses", right)}
            </>
          )}
        </div>
      )}
      {shared && <p className="text-xs text-mut">{shared}</p>}
      {failed && (
        <p className="text-xs text-mut">
          Couldn't load what uses what: {error.message}
        </p>
      )}
    </section>
  );
}

/** A curve from each of `from` rows to each of `to`, as wide as its place. */
function Lines({ from, to, rows }: { from: number; to: number; rows: number }) {
  const height = rows * rowHeight;
  return (
    <svg
      aria-hidden="true"
      viewBox={`0 0 100 ${height}`}
      preserveAspectRatio="none"
      className="w-full fill-none stroke-field @max-md:hidden"
      style={{ height }}
    >
      {curves(from, to, rows).map((d) => (
        <path key={d} d={d} vectorEffect="non-scaling-stroke" />
      ))}
    </svg>
  );
}

/** One side: a name a row, its variables beside it in a list. */
function Names({
  serviceRef: ref,
  title,
  side: { rows, more },
  icon,
}: {
  serviceRef: ServiceRef;
  title: string;
  side: Side;
  icon: (service: ServiceView) => IconName;
}) {
  const before = title === "Reached from";
  return (
    <div className={`min-w-0 ${before ? "" : "@md:pl-2.5"}`}>
      <h2 className="text-xs text-mut @md:sr-only">{title}</h2>
      <ul>
        {rows.map((row) => (
          <li
            key={row.key}
            className="flex min-h-[34px] items-center @max-md:justify-between @max-md:gap-x-4 @md:h-[34px]"
          >
            {row.kind === "service" ? (
              <Neighbour row={row} icon={icon(row.service)} />
            ) : row.kind === "database" ? (
              <SharedDatabase row={row} />
            ) : row.kind === "domain" ? (
              <DomainName serviceRef={ref} domain={row.domain} />
            ) : (
              <More serviceRef={ref} more={more} />
            )}
            {"variables" in row && row.variables.length > 0 && (
              <span className="min-w-0 text-right text-xs wrap-anywhere text-mut @md:sr-only">
                <span className="sr-only">through </span>
                {row.variables.join(", ")}
              </span>
            )}
            {before && (
              <span
                aria-hidden
                className="mt-[16px] ml-2.5 h-px min-w-0 flex-1 self-start bg-field @max-md:hidden"
              />
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

const nameLook = (trouble: boolean) =>
  `flex min-h-[28px] min-w-0 items-center gap-2 @max-md:max-w-[70%] @max-md:flex-none ${trouble ? "text-warn" : ""}`;

function Name({
  icon,
  text,
  trouble,
}: {
  icon: IconName;
  text: string;
  trouble: ReactNode;
}) {
  return (
    <>
      <Icon name={icon} size={15} className="shrink-0" />
      <span className="truncate">{text}</span>
      {trouble && (
        <span className="flex-none text-2xs">
          <Glyph char="▲" />
          <span className="sr-only">, {trouble}</span>
        </span>
      )}
    </>
  );
}

function Neighbour({
  row: { service: s, variables },
  icon,
}: {
  row: Extract<Around, { kind: "service" }>;
  icon: IconName;
}) {
  const org = useOrg();
  const { tone, label } = serviceState(s);
  const trouble =
    tone === "fail" || tone === "warn"
      ? label
      : s.uptime?.state === "down" && "an uptime check is down";
  return (
    <Link
      to="/$org/$project/$environment/$service"
      params={{ org, ...refOf(s.service) }}
      title={[
        `${s.service.name}: ${trouble || label}`,
        variables.length > 0 && `Through ${variables.join(", ")}`,
      ]
        .filter(Boolean)
        .join("\n")}
      className={`${nameLook(!!trouble)} no-underline hover:underline`}
    >
      <Name icon={icon} text={s.service.name} trouble={trouble} />
    </Link>
  );
}

function SharedDatabase({
  row: { database: d, variables },
}: {
  row: Extract<Around, { kind: "database" }>;
}) {
  const org = useOrg();
  return (
    <Link
      to="/$org/$project/$environment/$service"
      params={{
        org,
        project: d.database,
        environment: d.environment,
        service: d.database,
      }}
      title={`${d.name}: shared database\nThrough ${variables.join(", ")}`}
      className={`${nameLook(false)} no-underline hover:underline`}
    >
      <Name icon="database" text={d.name} trouble={undefined} />
    </Link>
  );
}

/** A domain: opens the site once it's live, and its settings until then. */
function DomainName({
  serviceRef: ref,
  domain: d,
}: {
  serviceRef: ServiceRef;
  domain: Domain;
}) {
  const org = useOrg();
  const trouble =
    domainNeedsAttention(d) &&
    (d.status === "error" ? "not working" : "waiting for DNS");
  const name = <Name icon="globe" text={d.hostname} trouble={trouble} />;
  const title = `${d.hostname}${trouble ? `: ${trouble}` : ""}`;
  const look = `${nameLook(!!trouble)} no-underline hover:underline`;
  if (d.status !== "active")
    return (
      <Link
        to="/$org/$project/$environment/$service/settings"
        params={{ org, ...ref }}
        hash="domains"
        title={title}
        className={look}
      >
        {name}
      </Link>
    );
  if (isWildcard(d.hostname))
    return (
      <span title={title} className={nameLook(false)}>
        {name}
      </span>
    );
  return (
    <a
      href={d.url}
      target="_blank"
      rel="noreferrer"
      title={title}
      className={look}
    >
      {name}
    </a>
  );
}

/** The way to what a side leaves out: its domains' settings, else the project. */
function More({
  serviceRef: ref,
  more: { count, domains },
}: {
  serviceRef: ServiceRef;
  more: Side["more"];
}) {
  const org = useOrg();
  const look =
    "inline-flex min-h-[28px] items-center whitespace-nowrap text-mut no-underline hover:text-fg";
  return domains ? (
    <Link
      to="/$org/$project/$environment/$service/settings"
      params={{ org, ...ref }}
      hash="domains"
      className={look}
    >
      {count} more {count === 1 ? "domain" : "domains"}
    </Link>
  ) : (
    <Link
      to="/$org/$project/$environment"
      params={{ org, ...envPath(ref) }}
      className={look}
    >
      {count} more
    </Link>
  );
}
