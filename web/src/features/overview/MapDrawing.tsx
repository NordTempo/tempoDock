import { Link } from "@tanstack/react-router";
import { isDatabase } from "../../data/queries";
import type { ServiceLink, ServiceView } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Icon, type IconName } from "../../ui/icons";
import { serviceState, type Tone, toneText } from "../../ui/status";
import type { MapPoint, MapService, ServiceMapLayout } from "./mapLayout";

const nameHeight = 28;
const maxName = 220;

/** What a service that needs a look says after its name; the rest are plain. */
const noteOf = (s: ServiceView) => {
  const { tone, label } = serviceState(s);
  return [
    (tone === "fail" || tone === "warn" || tone === "prog") && label,
    s.service.staged === "archive" && "archive staged",
  ]
    .filter(Boolean)
    .join(", ");
};

const pen = document.createElement("canvas").getContext("2d");

/** How wide `text` is in the page's font at `size` pixels. */
export function textWidth(text: string, size: number) {
  if (!pen) return text.length * size * 0.55;
  pen.font = `${size}px ${getComputedStyle(document.body).fontFamily}`;
  return pen.measureText(text).width;
}

/** A name's width on the map: its icon, itself, its note and room for a line to start. */
export const widthOf = (s: ServiceView) => {
  const note = noteOf(s);
  return Math.min(
    maxName,
    31 + textWidth(s.service.name, 15) + (note ? 8 + textWidth(note, 14) : 0),
  );
};

const holdsData = (s: ServiceView) =>
  !!s.service.template || isDatabase(s.service);

/**
 * The icon that says what a service is for, as far as Dock can tell: a
 * database, a site with a domain, something others call, a worker that
 * only calls others, else a plain box.
 */
export function serviceIcon(
  s: ServiceView,
  links: readonly Pick<ServiceLink, "from" | "to">[],
): IconName {
  const { name } = s.service;
  if (holdsData(s)) return "database";
  if (s.domains.length > 0) return "globe";
  if (links.some((l) => l.to === name && l.from)) return "bolt";
  return links.some((l) => l.from === name) ? "gear" : "box";
}

const mapTone: Record<Tone, string> = { ...toneText, ok: "", info: "" };

/** What decides where a service sits on a map; its state doesn't. */
export const toMapService = (s: ServiceView): MapService => ({
  name: s.service.name,
  front: s.domains.length > 0,
  data: holdsData(s),
});

/** The look of a service's link on a map: plain unless it needs a look. */
export const serviceLinkClass = (s: ServiceView) =>
  `flex min-w-0 items-center gap-2 hover:underline ${mapTone[serviceState(s).tone]}`;

/** What a service's link on a map holds: its icon, name and, unless it's fine, its state. */
export function ServiceName({
  service: s,
  links,
}: {
  service: ServiceView;
  links: readonly Pick<ServiceLink, "from" | "to">[];
}) {
  const note = noteOf(s);
  return (
    <>
      <Icon name={serviceIcon(s, links)} size={15} className="shrink-0" />
      <span className="truncate">{s.service.name}</span>
      {note ? (
        <span className="shrink-0 text-xs">{note}</span>
      ) : (
        <span className="sr-only">, {serviceState(s).label}</span>
      )}
    </>
  );
}

/** The width of each column's widest name. */
function columnWidths(
  services: readonly ServiceView[],
  places: ServiceMapLayout["places"],
) {
  const widths: number[] = [];
  for (const s of services) {
    const at = places.get(s.service.name)?.column ?? 0;
    widths[at] = Math.max(widths[at] ?? 0, widthOf(s));
  }
  return widths;
}

const sum = (ns: readonly number[]) => ns.reduce((a, b) => a + b, 0);

/** The narrowest a map can be drawn with `gap` between its columns. */
export function mapWidth(
  services: readonly ServiceView[],
  { places }: ServiceMapLayout,
  gap: number,
) {
  const widths = columnWidths(services, places);
  return sum(widths) + (widths.length - 1) * gap;
}

/**
 * Services as names with a line from each to the ones it uses, spread
 * over `width` with at most `gap[1]` between columns and at least
 * `gap[0]`. `lit` keeps one service and its lines lit and dims the rest;
 * `onPoint` and `onFocus` say which one is pointed at and focused.
 */
export function MapDrawing({
  services,
  links,
  layout,
  width: room,
  gap: [least, most],
  row,
  lit,
  onPoint,
  onFocus,
  describe,
}: {
  services: readonly ServiceView[];
  links: readonly ServiceLink[];
  layout: ServiceMapLayout;
  width: number;
  gap: readonly [least: number, most: number];
  /** Pixels from one row to the next. */
  row: number;
  lit?: string;
  onPoint?: (name: string | undefined) => void;
  onFocus?: (name: string | undefined) => void;
  /** What a screen reader hears after a service's name and state. */
  describe?: (name: string) => string;
}) {
  const org = useOrg();
  const { places, lines, rows } = layout;
  const widths = columnWidths(services, places);
  const gap = Math.min(
    most,
    Math.max(least, (room - sum(widths)) / Math.max(1, widths.length - 1)),
  );
  const ends = new Map(services.map((s) => [s.service.name, widthOf(s)]));
  const x = (p: MapPoint) => sum(widths.slice(0, p.column).map((w) => w + gap));
  const y = (p: MapPoint) => p.row * row + nameHeight / 2;
  const width = sum(widths) + (widths.length - 1) * gap;
  const height = (rows - 1) * row + nameHeight;

  const path = (points: readonly MapPoint[], from: string) =>
    points
      .map((p, i) => {
        const before = points[i - 1];
        const name = ends.get(from) ?? 0;
        if (!before) return `M${x(p) + name} ${y(p)}`;
        const start =
          x(before) + (i === 1 ? name : (widths[before.column] ?? 0));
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

  return (
    <div className="relative" style={{ width, height }}>
      <svg
        aria-hidden="true"
        width={width}
        height={height}
        className="absolute inset-0 fill-none"
      >
        {lines.map(({ link, from, to, points }) => {
          const on = from === lit || to === lit;
          return (
            <path
              key={link}
              d={path(points, from)}
              className={`${on ? "stroke-fg" : "stroke-field"} ${dim(on)}`}
            />
          );
        })}
      </svg>
      {services.map((s) => {
        const { name, project, environment } = s.service;
        const at = places.get(name);
        if (!at) return null;
        return (
          <Link
            key={s.service.id}
            to="/$org/$project/$environment/$service"
            params={{ org, project, environment, service: name }}
            title={serviceState(s).label}
            onPointerEnter={() => onPoint?.(name)}
            onPointerLeave={() => onPoint?.(undefined)}
            onFocus={() => onFocus?.(name)}
            onBlur={() => onFocus?.(undefined)}
            className={`absolute ${serviceLinkClass(s)} ${dim(name === lit || beside.has(name))}`}
            style={{
              left: x(at),
              top: y(at) - nameHeight / 2,
              height: nameHeight,
              maxWidth: maxName,
            }}
          >
            <ServiceName service={s} links={links} />
            {describe?.(name) && (
              <span className="sr-only">, {describe(name)}</span>
            )}
          </Link>
        );
      })}
    </div>
  );
}
