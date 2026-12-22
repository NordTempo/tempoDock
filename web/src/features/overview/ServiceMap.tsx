import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useMemo, useState } from "react";
import { ApiError } from "../../api/client";
import { queries, serviceRef } from "../../data/queries";
import type {
  EnvironmentView,
  ServiceLink,
  ServiceView,
} from "../../data/types";
import { useOrg } from "../../shell/location";
import { Icon, type IconName } from "../../ui/icons";
import { serviceState, type Tone, toneText } from "../../ui/status";
import { layoutServices, type MapPoint } from "./mapLayout";

const none: ServiceLink[] = [];

/** Services and lines a map can hold and still be read, and laid out at once. */
const mapHolds = 250;

const rowHeight = 34;
const nameHeight = 28;
const gap = 88;
const maxName = 190;

/** A name's width on the map, close enough to start its lines after it. */
const nameWidth = (name: string) => Math.min(maxName, 34 + name.length * 7.9);

const isDatabase = ({ service }: ServiceView) =>
  !!service.template || !!service.data_engine;

const iconOf = (s: ServiceView): IconName =>
  isDatabase(s) ? "database" : s.domains.length > 0 ? "globe" : "box";

/** Only what needs a look is coloured: a healthy service is plain. */
const mapTone: Record<Tone, string> = { ...toneText, ok: "", info: "" };

const names = (links: readonly ServiceLink[]) =>
  links.map((l) => `${l.to} (${(l.variables ?? []).join(", ")})`).join(", ");

/**
 * How the environment's services connect, as their variables say: a line
 * per service pointing at another, which it lights up when pointed at.
 * On a phone, or with more than a map can hold, a line of text per
 * service; on a phone it comes after the services. Nothing shows while
 * no variable points at a service, or to someone who can't list variables.
 */
export function ServiceMap({ env }: { env: EnvironmentView }) {
  const { environment, services } = env;
  const { data: links = none, error } = useQuery(
    queries.serviceLinks({
      project: environment.project,
      environment: environment.name,
    }),
  );
  const own = useMemo(() => links.filter((l) => l.from), [links]);
  if (links.length === 0)
    return error && !(error instanceof ApiError && error.status === 403) ? (
      <p className="text-xs text-mut max-sm:order-last">
        Couldn't load what uses what: {error.message}
      </p>
    ) : null;
  const shared = links.filter((l) => !l.from);
  const drawn = services.length + own.length <= mapHolds;
  const sharedText =
    shared.length > 0 ? `Shared variables point at ${names(shared)}.` : "";
  return (
    <section aria-label="What uses what" className="max-sm:order-last">
      {own.length > 0 && (
        <>
          {drawn && (
            <Lines services={services} links={own} shared={sharedText} />
          )}
          <div className={drawn ? "sm:hidden" : ""}>
            <Uses services={services} links={own} />
          </div>
        </>
      )}
      {sharedText && (
        <p
          className={`text-xs text-mut ${own.length > 0 ? "mt-2" : ""} ${own.length > 0 && drawn ? "sm:hidden" : ""}`}
        >
          {sharedText}
        </p>
      )}
    </section>
  );
}

function Lines({
  services,
  links,
  shared,
}: {
  services: readonly ServiceView[];
  links: readonly ServiceLink[];
  /** What the line under the map says while no service is pointed at. */
  shared: string;
}) {
  const org = useOrg();
  const [pointed, setPointed] = useState<string>();
  const [focused, setFocused] = useState<string>();
  const lit = pointed ?? focused;
  const { places, lines, rows } = useMemo(
    () =>
      layoutServices(
        services.map((s) => ({
          name: s.service.name,
          front: s.domains.length > 0,
          data: isDatabase(s),
        })),
        links,
      ),
    [services, links],
  );
  const widths: number[] = [];
  for (const [name, { column }] of places)
    widths[column] = Math.max(widths[column] ?? 0, nameWidth(name));
  const lefts = widths.map((_, i) =>
    widths.slice(0, i).reduce((sum, w) => sum + w + gap, 0),
  );
  const x = (p: MapPoint) => lefts[p.column] ?? 0;
  const y = (p: MapPoint) => p.row * rowHeight + nameHeight / 2;
  const width = (lefts.at(-1) ?? 0) + (widths.at(-1) ?? 0);
  const height = (rows - 1) * rowHeight + nameHeight;

  const path = (points: readonly MapPoint[], from: string) =>
    points
      .map((p, i) => {
        const before = points[i - 1];
        if (!before) return `M${x(p) + nameWidth(from)} ${y(p)}`;
        const start =
          x(before) +
          (i === 1 ? nameWidth(from) : (widths[before.column] ?? 0));
        const end = x(p) - 8;
        const mid = (start + end) / 2;
        const curve = `C${mid} ${y(before)} ${mid} ${y(p)} ${end} ${y(p)}`;
        return i < points.length - 1
          ? `${curve}H${x(p) + (widths[p.column] ?? 0)}`
          : curve;
      })
      .join("");

  const beside = new Set(
    links.flatMap((l) =>
      l.from === lit ? [l.to] : l.to === lit && l.from ? [l.from] : [],
    ),
  );
  const dim = (on: boolean) => (lit && !on ? "opacity-25" : "");
  const said = (name: string) => {
    const uses = links.filter((l) => l.from === name);
    const usedBy = links.filter((l) => l.to === name).map((l) => l.from);
    const parts = [
      uses.length > 0 && `uses ${names(uses)}`,
      usedBy.length > 0 && `is used by ${usedBy.join(", ")}`,
    ].filter(Boolean);
    return parts.join(" and ") || "has no variable to or from a service here";
  };

  return (
    <div className="max-sm:hidden">
      <div className="overflow-x-auto">
        <div className="relative" style={{ width, height }}>
          <svg
            aria-hidden="true"
            width={width}
            height={height}
            className="absolute inset-0 fill-none"
          >
            {lines.map(({ from, to, points }) => {
              const on = from === lit || to === lit;
              return (
                <path
                  key={`${from} ${to}`}
                  d={path(points, from)}
                  className={`${on ? "stroke-fg" : "stroke-field"} ${dim(on)}`}
                />
              );
            })}
          </svg>
          {services.map((s) => {
            const { name } = s.service;
            const at = places.get(name);
            if (!at) return null;
            const state = serviceState(s);
            return (
              <Link
                key={s.service.id}
                to="/$org/$project/$environment/$service"
                params={{ org, ...serviceRef(s.service) }}
                title={state.label}
                onPointerEnter={() => setPointed(name)}
                onPointerLeave={() => setPointed(undefined)}
                onFocus={() => setFocused(name)}
                onBlur={() => setFocused(undefined)}
                className={`absolute flex items-center gap-2 hover:underline ${mapTone[state.tone]} ${dim(name === lit || beside.has(name))}`}
                style={{
                  left: x(at),
                  top: y(at) - nameHeight / 2,
                  height: nameHeight,
                  maxWidth: maxName,
                }}
              >
                <Icon name={iconOf(s)} size={14} className="shrink-0" />
                <span className="truncate">{name}</span>
                <span className="sr-only">, {said(name)}</span>
              </Link>
            );
          })}
        </div>
      </div>
      {/* Each text has the same place, which is as tall as the longest. */}
      <div className="mt-2 grid min-h-5 text-xs text-mut">
        {[undefined, ...places.keys()].map((name) => (
          <p
            key={name ?? ""}
            className={`[grid-area:1/1] ${name === lit ? "" : "invisible"}`}
          >
            {name ? `${name} ${said(name)}` : shared}
          </p>
        ))}
      </div>
    </div>
  );
}

/** The same as text, where a map doesn't fit: who uses what. */
function Uses({
  services,
  links,
}: {
  services: readonly ServiceView[];
  links: readonly ServiceLink[];
}) {
  const uses = services
    .map((s) => ({
      name: s.service.name,
      to: links.filter((l) => l.from === s.service.name).map((l) => l.to),
    }))
    .filter((s) => s.to.length > 0);
  return (
    <>
      <h2 className="mb-2 font-medium">What uses what</h2>
      <ul className="flex flex-col gap-1.5">
        {uses.map(({ name, to }) => (
          <li key={name}>
            {name} <span className="text-mut">uses {to.join(", ")}</span>
          </li>
        ))}
      </ul>
    </>
  );
}
