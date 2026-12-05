import {
  type GeoPermissibleObjects,
  type GeoProjection,
  geoArea,
  geoBounds,
  geoCentroid,
  geoContains,
  geoDistance,
  geoGraticule10,
  geoNaturalEarth1,
  geoOrthographic,
  geoPath,
} from "d3-geo";
import type { Feature, FeatureCollection, Geometry } from "geojson";
import { type PointerEvent, useEffect, useRef, useState } from "react";
import { feature } from "topojson-client";
import { useMountEffect, useResizeObserver } from "../../../ui/hooks";
import type { AnalyticsRow, Place, Route, SiteServer } from "../data";
import { count, country } from "../parts";
import { centres } from "./centres";
import world50 from "./world-50m.json?url";
import world110 from "./world-110m.json?url";

// Where a site's visitors are, on a map (ADR 0117; the whole-page mock
// Saile picked on 2026-11-29): a globe or a flat map of the countries, a
// dot per city in Visitors, countries shaded by visitors in Areas, and in
// Servers (ADR 0118) a line from each city to the server that answered
// it, coloured by how long its pages waited for their first byte.
// Zoomed in, each country in view is drawn by its regions (states,
// counties), fetched then, and shaded by the visitors of the cities in
// them. Canvas 2D with d3-geo, loaded with the site's Globe view. It never
// animates: it draws when its data, size or highlight change and while
// dragged, once per frame at most. The land (countries, regions and their
// borders) is drawn into a layer of its own, again only when the view or
// the data change, so a new highlight costs a copy of it and the dots,
// lines and labels on top.

/**
 * What the map shows: cities with lines to the servers that answered
 * them, cities as dots, or countries and regions shaded.
 */
export type MapMode = "servers" | "visitors" | "areas";

/** What is under the pointer or picked in the list beside the map. */
export type Spot =
  | { kind: "country"; code: string }
  | { kind: "place"; key: string }
  | { kind: "region"; code: string }
  | { kind: "route"; key: string }
  | { kind: "server"; id: number };

/** A place's key in a Spot: its country, region and city. */
export const placeKey = (p: Place) =>
  `${p.country}|${p.region ?? ""}|${p.city}`;

/** A route's key in a Spot: its city and server. */
export const routeKey = (r: Route) => `${placeKey(r)}|${r.server}`;

const spotId = (s: Spot) =>
  s.kind === "server"
    ? String(s.id)
    : s.kind === "place" || s.kind === "route"
      ? s.key
      : s.code;

const same = (a: Spot | null, b: Spot | null) =>
  a === b || (!!a && !!b && a.kind === b.kind && spotId(a) === spotId(b));

/** Waits for the first byte under FAST read as fast, from SLOW as slow. */
export const FAST = 200;
export const SLOW = 500;

/** How a median wait for the first byte reads; none when unmeasured. */
export const speed = (ms: number) =>
  ms <= 0 ? "none" : ms < FAST ? "ok" : ms < SLOW ? "warn" : "fail";

/** speed's colours on the map: the UI's ok, warn and fail. */
const SPEED: Record<ReturnType<typeof speed>, string> = {
  ok: "#4ade80",
  warn: "#fbbf24",
  fail: "#f87171",
  none: "#93c5fd",
};

/** A country or region as drawn: its outline and what labels it. */
type Area = {
  /** ISO 3166-1 alpha-2 for a country, ISO 3166-2 for a region. */
  code: string;
  name: string;
  country: string;
  shape: Feature<Geometry>;
  centre: [number, number];
  /** Its area in steradians, for which labels fit. */
  size: number;
  /** Its bounding box, [[west, south], [east, north]], west past east
   * when it crosses the antimeridian: checked before its outline. */
  bounds: [[number, number], [number, number]];
};

/** Whether a point may be in an area: inside its bounding box. */
function near(a: Area, [x, y]: [number, number]) {
  const [[w, s], [e, n]] = a.bounds;
  if (y < s || y > n) return false;
  return w <= e ? x >= w && x <= e : x >= w || x <= e;
}

/** Whether a point is in an area. */
const contains = (a: Area, ll: [number, number]) =>
  near(a, ll) && geoContains(a.shape, ll);

type Topology = Parameters<typeof feature>[0];

/** The areas of a TopoJSON file's one object. */
function areas(topo: Topology, object: string, region: boolean): Area[] {
  // The files are ours (scripts/globe): features with geometry.
  const fc = feature(topo, object) as
    | Feature<Geometry>
    | FeatureCollection<Geometry>;
  const list = "features" in fc ? fc.features : [fc];
  // Largest first: labels go to the areas they fit best.
  return list
    .flatMap((f): Area[] => {
      const props = (f.properties ?? {}) as { n?: string; c?: string };
      const code = region ? (props.c ?? "") : String(f.id ?? "");
      // A country without a code (Northern Cyprus) is drawn as land but
      // never named or hovered.
      if ((region && !code) || !f.geometry) return [];
      const at = region ? undefined : centres[code];
      return [
        {
          code,
          name: region ? (props.n ?? code) : code && country(code),
          country: region ? code.slice(0, 2) : code,
          shape: f,
          centre: at ? [at[1], at[0]] : geoCentroid(f),
          size: geoArea(f),
          bounds: geoBounds(f),
        },
      ];
    })
    .sort((a, b) => b.size - a.size);
}

// The map's data, fetched once per page load and kept: the world at two
// levels of detail, and each country's regions when first zoomed in on.
// no-inline: a small file would become a data: URL, which the UI's CSP
// (connect-src 'self') doesn't let it fetch.
const regionFiles = import.meta.glob<string>("./regions/*.json", {
  query: "?url&no-inline",
  import: "default",
  eager: true,
});
// A file being fetched holds the maps waiting for it.
const loaded = new Map<string, Area[] | Set<() => void>>();

/**
 * Fetches a map file once; `done` runs when it arrives. A failed fetch is
 * forgotten, so the next draw that needs the file asks again.
 */
function load(
  key: string,
  url: string | undefined,
  read: (t: Topology) => Area[],
  done: () => void,
) {
  const v = loaded.get(key);
  if (v instanceof Set) v.add(done);
  if (v || !url) return;
  const waiting = new Set([done]);
  loaded.set(key, waiting);
  fetch(url)
    .then((r) => (r.ok ? r.json() : Promise.reject(new Error(r.statusText))))
    .then((t: Topology) => {
      loaded.set(key, read(t));
      for (const f of waiting) f();
    })
    .catch(() => loaded.delete(key));
}
const got = (key: string) => {
  const v = loaded.get(key);
  return Array.isArray(v) ? v : undefined;
};

// Map colours: the page's black, a blue-black sea, grey land; the
// visitors in the UI's info blue.
const C = {
  sea: "#060b14",
  land: "#16181d",
  hover: "#20242c",
  border: "#2f343d",
  region: "#262a33",
  grid: "rgba(255,255,255,0.035)",
  rim: "rgba(147,197,253,0.35)",
  label: "rgba(228,228,231,0.8)",
  small: "rgba(185,185,193,0.72)",
  dot: "#93c5fd",
  halo: "rgba(147,197,253,0.16)",
  on: "#dbeafe",
};

/** A shade of blue for a share of the most visitors. */
export const shade = (t: number) =>
  `rgba(147,197,253,${(0.12 + 0.78 * Math.sqrt(Math.max(0, Math.min(1, t)))).toFixed(2)})`;

/** Zoom past which countries are drawn by their regions. */
const DETAIL = 2.6;
const ZMIN = 0.8;
const ZMAX = 64;
/** Regions are fetched for at most this many countries in view. */
const MAX_DETAIL = 8;

type View = {
  /** The point in the middle, [lon, lat]. */
  centre: [number, number];
  zoom: number;
};

/** Fills and strokes GeoJSON on a canvas, projected with p. */
function pen(g: CanvasRenderingContext2D, p: GeoProjection) {
  const path = geoPath(p, g);
  return {
    fill: (o: GeoPermissibleObjects, colour: string) => {
      g.beginPath();
      path(o);
      g.fillStyle = colour;
      g.fill();
    },
    stroke: (o: GeoPermissibleObjects, colour: string, width: number) => {
      g.beginPath();
      path(o);
      g.strokeStyle = colour;
      g.lineWidth = width;
      g.stroke();
    },
  };
}

/** The map's projection for a view and size. */
function projection(
  flat: boolean,
  v: View,
  w: number,
  h: number,
): GeoProjection {
  if (flat) {
    const p = geoNaturalEarth1()
      .rotate([-v.centre[0], 0])
      .scale((w / 6.2) * v.zoom)
      .translate([w / 2, h / 2])
      .precision(0.3);
    // Moves the view's latitude to the middle, but never so far that
    // the map's top or bottom edge comes into view (when it is taller
    // than the view; else it sits in the middle).
    const y = p([v.centre[0], v.centre[1]])?.[1] ?? h / 2;
    const top = p([v.centre[0], 90])?.[1] ?? 0;
    const bottom = p([v.centre[0], -90])?.[1] ?? h;
    let dy = h / 2 - y;
    if (bottom - top <= h) dy = h / 2 - (top + bottom) / 2;
    else dy = Math.min(-top, Math.max(h - bottom, dy));
    return p.translate([w / 2, h / 2 + dy]);
  }
  return geoOrthographic()
    .rotate([-v.centre[0], -v.centre[1]])
    .scale(Math.min(w, h) * 0.45 * v.zoom)
    .translate([w / 2, h / 2])
    .clipAngle(90)
    .precision(0.3);
}

/** A dot drawn this frame, for finding what is under the pointer. */
type Drawn = { x: number; y: number; r: number; spot: Spot };

export default function Globe({
  countries,
  places,
  routes,
  servers,
  mode,
  flat,
  hover,
  onHover,
  onPick,
}: {
  /** Countries by ISO code, with their visitors. */
  countries: AnalyticsRow[];
  /** Cities with coordinates, most visitors first. */
  places: Place[];
  /** Each city's visitors by the server that answered them (Servers). */
  routes: Route[];
  /** The servers that answered, with where they are when known. */
  servers: SiteServer[];
  mode: MapMode;
  flat: boolean;
  /** What is highlighted, from the map or the list beside it. */
  hover: Spot | null;
  onHover: (s: Spot | null) => void;
  /** A city was clicked: filter by it. */
  onPick: (p: Place) => void;
}) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const [size, setSize] = useState({ w: 0, h: 0 });
  // Bumped as map files arrive, to draw them.
  const [files, setFiles] = useState(0);
  const arrived = () => setFiles((n) => n + 1);
  const view = useRef<View | null>(null);
  // Opens on the visitors: on the country with most of them, a little
  // towards the equator so the countries around it show too.
  if (!view.current && countries.length) {
    const c = centres[countries[0]?.value ?? ""];
    view.current = { centre: c ? [c[1], c[0] * 0.8] : [10, 30], zoom: 1.5 };
  }
  /** The view now: handlers read it, not a render's copy. */
  const current = (): View => view.current ?? { centre: [10, 30], zoom: 1 };
  // Zooming renders again, for what shows the zoom (the regions hint).
  const [, setZoomed] = useState(0);
  const drawn = useRef<Drawn[]>([]);
  // The countries drawn by their regions this frame, for the pointer.
  const drawnRegions = useRef(new Set<string>());
  const queued = useRef(0);
  // The land as last drawn, and what it was drawn for.
  const land = useRef<{ key: unknown[]; layer: HTMLCanvasElement } | null>(
    null,
  );
  // The tooltip, moved with the pointer without rendering.
  const tipEl = useRef<HTMLDivElement>(null);
  const setTip = (t: { x: number; y: number; text: string } | null) => {
    const el = tipEl.current;
    if (!el) return;
    el.hidden = !t;
    if (!t) return;
    el.textContent = t.text;
    el.style.left = `${t.x + 12}px`;
    el.style.top = `${t.y + 12}px`;
  };

  useMountEffect(() => {
    load("world-110m", world110, (t) => areas(t, "countries", false), arrived);
    return () => {
      cancelAnimationFrame(queued.current);
      queued.current = 0;
    };
  });

  const byCountry = new Map(countries.map((r) => [r.value, r.visitors]));
  // Where each server is, when its address could be placed.
  const serverAt = new Map(
    servers.flatMap((s) =>
      s.lat != null && s.lon != null
        ? [[s.id, [s.lon, s.lat] as [number, number]] as const]
        : [],
    ),
  );
  const mostRoute = Math.max(1, ...routes.map((r) => r.visitors));
  const mostCountry = Math.max(1, ...countries.map((r) => r.visitors));
  const mostPlace = Math.max(1, ...places.map((p) => p.visitors));
  const placed = new Set(places.map((p) => p.country));
  // Each country's visitors by region, worked out once per list of
  // places, not per frame.
  const counted = useRef<{
    places: Place[];
    by: Map<string, Map<string, number>>;
  }>({ places, by: new Map() });
  if (counted.current.places !== places)
    counted.current = { places, by: new Map() };
  const regionCounts = (cc: string, rs: Area[]) => {
    let m = counted.current.by.get(cc);
    if (!m) {
      m = new Map();
      for (const pl of places) {
        const r = pl.country === cc ? regionOf(rs, pl) : undefined;
        if (r) m.set(r.code, (m.get(r.code) ?? 0) + pl.visitors);
      }
      counted.current.by.set(cc, m);
    }
    return m;
  };

  const draw = () => {
    queued.current = 0;
    const v = current();
    const el = canvas.current;
    const g = el?.getContext("2d");
    const { w, h } = size;
    if (!el || !g || !w || !h) return;
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    if (el.width !== Math.round(w * dpr) || el.height !== Math.round(h * dpr)) {
      el.width = Math.round(w * dpr);
      el.height = Math.round(h * dpr);
    }
    const p = projection(flat, v, w, h);
    const { fill, stroke } = pen(g, p);

    // The middle of the globe, and whether a point faces the viewer.
    const middle: [number, number] = [v.centre[0], v.centre[1]];
    const facing = (ll: [number, number], margin = 1.5) =>
      flat || geoDistance(ll, middle) < margin;
    const detail = v.zoom >= DETAIL;
    if (v.zoom >= 1.8) {
      load("world-50m", world50, (t) => areas(t, "countries", false), arrived);
    }
    const world =
      (v.zoom >= 1.8 && got("world-50m")) || got("world-110m") || [];

    // Zoomed in: the countries in view nearest the middle get their
    // regions, those with visitors first.
    const detailed = new Map<string, Area[]>();
    if (detail) {
      const near = world
        .filter((a) => facing(a.centre, 1.2) && inView(p, a.centre, w, h, a))
        .sort(
          (a, b) =>
            Number(byCountry.has(b.code)) - Number(byCountry.has(a.code)) ||
            geoDistance(a.centre, middle) - geoDistance(b.centre, middle),
        )
        .slice(0, MAX_DETAIL);
      for (const a of near) {
        const key = `regions/${a.code}`;
        load(
          key,
          regionFiles[`./regions/${a.code}.json`],
          (t) => areas(t, "regions", true),
          arrived,
        );
        const rs = got(key);
        if (rs) detailed.set(a.code, rs);
      }
    }
    // Each region's visitors, and the most in its country.
    const regionVisitors = new Map<string, number>();
    const mostRegion = new Map<string, number>();
    for (const [cc, rs] of detailed) {
      const m = regionCounts(cc, rs);
      for (const [code, n] of m) regionVisitors.set(code, n);
      mostRegion.set(cc, Math.max(0, ...m.values()));
    }

    // A country is shaded by its regions once they are drawn, unless none
    // of its visitors could be put in one: then it keeps its own shade.
    const byRegions = (cc: string) => (mostRegion.get(cc) ?? 0) > 0;
    const countryColour = (a: Area) => {
      const n = byCountry.get(a.code);
      return mode === "areas" && n && !byRegions(a.code)
        ? shade(n / mostCountry)
        : C.land;
    };
    const regionColour = (r: Area) => {
      const n = regionVisitors.get(r.code);
      return mode === "areas" && n
        ? shade(n / (mostRegion.get(r.country) ?? 1))
        : null;
    };

    // The land, drawn again only when what it shows changed.
    const key = [
      w,
      h,
      dpr,
      flat,
      mode,
      ...v.centre,
      v.zoom,
      countries,
      places,
      files,
    ];
    let drawnLand = land.current;
    if (!drawnLand || key.some((k, i) => k !== drawnLand?.key[i])) {
      const layer = drawnLand?.layer ?? document.createElement("canvas");
      layer.width = el.width;
      layer.height = el.height;
      const lg = layer.getContext("2d");
      if (!lg) return;
      lg.setTransform(dpr, 0, 0, dpr, 0, 0);
      lg.clearRect(0, 0, w, h);
      const l = pen(lg, p);
      l.fill({ type: "Sphere" }, C.sea);
      if (!flat) l.stroke({ type: "Sphere" }, C.rim, 1.2);
      l.stroke(geoGraticule10(), C.grid, 0.6);
      for (const a of world) {
        if (!facing(a.centre, 2.2) && a.size < 0.5) continue;
        l.fill(a.shape, countryColour(a));
      }
      for (const rs of detailed.values()) {
        for (const r of rs) {
          const colour = regionColour(r);
          if (colour) l.fill(r.shape, colour);
          l.stroke(r.shape, C.region, 0.7);
        }
      }
      for (const a of world) l.stroke(a.shape, C.border, detail ? 1.1 : 0.7);
      drawnLand = land.current = { key, layer };
    }
    g.setTransform(1, 0, 0, 1, 0, 0);
    g.clearRect(0, 0, el.width, el.height);
    g.drawImage(drawnLand.layer, 0, 0);
    g.setTransform(dpr, 0, 0, dpr, 0, 0);

    // The highlighted country or region, over the land.
    if (hover?.kind === "country") {
      const a = world.find((a) => a.code === hover.code);
      if (a) {
        const n = byCountry.get(a.code);
        fill(a.shape, mode === "areas" && n ? C.on : C.hover);
        for (const r of detailed.get(a.code) ?? []) {
          stroke(r.shape, C.region, 0.7);
        }
        stroke(a.shape, C.border, detail ? 1.1 : 0.7);
      }
    } else if (hover?.kind === "region") {
      const r = detailed
        .get(hover.code.slice(0, 2))
        ?.find((r) => r.code === hover.code);
      if (r) {
        fill(r.shape, mode === "areas" && regionColour(r) ? C.on : C.hover);
        stroke(r.shape, C.region, 0.7);
      }
    }

    const boxes: [number, number, number, number][] = [];
    const free = (b: [number, number, number, number]) => {
      if (
        boxes.some(
          (o) => b[0] < o[2] && b[2] > o[0] && b[1] < o[3] && b[3] > o[1],
        )
      )
        return false;
      boxes.push(b);
      return true;
    };
    const at = (ll: [number, number]) => {
      if (!facing(ll)) return null;
      const q = p(ll);
      return q && q[0] > -20 && q[0] < w + 20 && q[1] > -20 && q[1] < h + 20
        ? q
        : null;
    };
    const dots: Drawn[] = [];
    const grow = Math.min(2.2, v.zoom ** 0.35);
    if (mode === "servers") {
      // Quietest first, so the busiest lines are on top; lit ones last.
      const lit = (r: Route) =>
        same(hover, { kind: "route", key: routeKey(r) }) ||
        same(hover, { kind: "server", id: r.server });
      const lines = [...routes].reverse().sort((a, b) => +lit(a) - +lit(b));
      for (const r of lines) {
        const to = serverAt.get(r.server);
        if (!to) continue;
        const on = lit(r);
        g.globalAlpha = on ? 0.95 : 0.35;
        stroke(
          {
            type: "LineString",
            coordinates: [[r.lon, r.lat], to],
          },
          SPEED[speed(r.first_byte_ms)],
          (0.6 + 1.6 * Math.sqrt(r.visitors / mostRoute)) * (on ? 1.6 : 1),
        );
      }
      g.globalAlpha = 1;
    }
    if (mode === "servers" || mode === "visitors") {
      // Countries whose visitors have no city with coordinates yet (seen
      // before Dock kept them) get a dot at their middle.
      const cities =
        mode === "servers"
          ? routes.map((r) => ({
              ll: [r.lon, r.lat] as [number, number],
              n: r.visitors,
              most: mostRoute,
              spot: { kind: "route", key: routeKey(r) } as Spot,
              colour: SPEED[speed(r.first_byte_ms)],
            }))
          : places.map((pl) => ({
              ll: [pl.lon, pl.lat] as [number, number],
              n: pl.visitors,
              most: mostPlace,
              spot: { kind: "place", key: placeKey(pl) } as Spot,
              colour: C.dot,
            }));
      const spots = [
        ...cities,
        ...(mode === "visitors" ? countries : []).flatMap((r) => {
          const c = centres[r.value];
          return c && !placed.has(r.value)
            ? [
                {
                  ll: [c[1], c[0]] as [number, number],
                  n: r.visitors,
                  most: mostCountry,
                  spot: { kind: "country", code: r.value } as Spot,
                  colour: C.dot,
                },
              ]
            : [];
        }),
      ].sort((a, b) => b.n / b.most - a.n / a.most);
      for (const s of spots) {
        const q = at(s.ll);
        if (!q) continue;
        const r = (2 + 8 * Math.sqrt(s.n / s.most)) * grow;
        const on = same(hover, s.spot);
        g.beginPath();
        g.arc(q[0], q[1], r + 3, 0, 2 * Math.PI);
        g.fillStyle = C.halo;
        g.fill();
        g.beginPath();
        g.arc(q[0], q[1], r, 0, 2 * Math.PI);
        g.fillStyle = on ? "#fff" : s.colour;
        g.fill();
        g.lineWidth = 1.5;
        g.strokeStyle = "#000";
        g.stroke();
        dots.push({ x: q[0], y: q[1], r, spot: s.spot });
      }
    }
    // The servers, as squares over the cities, named beside.
    if (mode === "servers") {
      g.font = "600 12px Inter, system-ui, sans-serif";
      g.textAlign = "left";
      g.textBaseline = "middle";
      for (const s of servers) {
        const ll = serverAt.get(s.id);
        const q = ll && at(ll);
        if (!q) continue;
        const on = same(hover, { kind: "server", id: s.id });
        const half = on ? 7 : 5.5;
        g.fillStyle = "#fafafa";
        g.strokeStyle = "#000";
        g.lineWidth = 2;
        g.fillRect(q[0] - half, q[1] - half, 2 * half, 2 * half);
        g.strokeRect(q[0] - half, q[1] - half, 2 * half, 2 * half);
        const tw = g.measureText(s.name).width;
        if (free([q[0] + half + 3, q[1] - 8, q[0] + half + 7 + tw, q[1] + 8])) {
          g.fillText(s.name, q[0] + half + 5, q[1]);
        }
        dots.push({
          x: q[0],
          y: q[1],
          r: half + 2,
          spot: { kind: "server", id: s.id },
        });
      }
    }
    // Labels: cities once zoomed in, then regions, then countries, each
    // where it doesn't cover another.
    g.textBaseline = "middle";
    if (v.zoom >= 2.2) {
      g.font = "500 12px Inter, system-ui, sans-serif";
      g.textAlign = "left";
      for (const pl of places) {
        const q = at([pl.lon, pl.lat]);
        if (!q) continue;
        const r =
          mode === "visitors"
            ? (2 + 8 * Math.sqrt(pl.visitors / mostPlace)) * grow
            : 4;
        const tw = g.measureText(pl.city).width;
        if (!free([q[0] + r + 3, q[1] - 8, q[0] + r + 7 + tw, q[1] + 8]))
          continue;
        if (mode === "areas") {
          g.beginPath();
          g.arc(q[0], q[1], 2.5, 0, 2 * Math.PI);
          g.fillStyle = "#fafafa";
          g.fill();
        }
        g.fillStyle = "#fafafa";
        g.fillText(pl.city, q[0] + r + 5, q[1]);
      }
    }
    const scale = p.scale() ** 2;
    const label = (a: Area, min: number, font: string, colour: string) => {
      if (a.size * scale < min || !facing(a.centre, 1.4)) return;
      const q = p(a.centre);
      if (!q || q[0] < 0 || q[0] > w || q[1] < 0 || q[1] > h) return;
      g.font = font;
      const tw = g.measureText(a.name).width + 6;
      if (!free([q[0] - tw / 2, q[1] - 8, q[0] + tw / 2, q[1] + 8])) return;
      g.textAlign = "center";
      g.fillStyle = colour;
      g.fillText(a.name, q[0], q[1]);
    };
    for (const rs of detailed.values()) {
      for (const r of rs) {
        label(r, 2200, "11px Inter, system-ui, sans-serif", C.small);
      }
    }
    for (const a of world) {
      if (!a.code || detailed.has(a.code) || a.name.length > 18) continue;
      label(a, 900, "500 11.5px Inter, system-ui, sans-serif", C.label);
    }
    drawn.current = dots;
    drawnRegions.current = new Set(detailed.keys());
  };
  // The frame draws with the newest props, not those of the render that asked.
  const latest = useRef(draw);
  latest.current = draw;
  const redraw = () => {
    queued.current ||= requestAnimationFrame(() => latest.current());
  };
  // Redraw after every render: the data, the highlight or the size changed.
  useEffect(redraw);

  const box = useResizeObserver<HTMLDivElement>((el) =>
    setSize({ w: Math.floor(el.clientWidth), h: Math.floor(el.clientHeight) }),
  );

  const zoomTo = (zoom: number, centre?: [number, number]) => {
    view.current = {
      centre: centre ?? current().centre,
      zoom: Math.max(ZMIN, Math.min(ZMAX, zoom)),
    };
    setTip(null);
    setZoomed((n) => n + 1);
    redraw();
  };
  // Wheel zooms the map, not the page: a listener that isn't passive.
  const wheel = (el: HTMLCanvasElement | null) => {
    canvas.current = el;
    if (!el) return;
    const on = (e: WheelEvent) => {
      e.preventDefault();
      const z = view.current?.zoom ?? 1;
      zoomTo(z * (e.deltaY < 0 ? 1.15 : 1 / 1.15), view.current?.centre);
    };
    el.addEventListener("wheel", on, { passive: false });
    return () => el.removeEventListener("wheel", on);
  };

  /** The coordinates under the pointer, if on the map. */
  const lonLat = (e: PointerEvent | React.MouseEvent) => {
    const b = e.currentTarget.getBoundingClientRect();
    const x = e.clientX - b.left;
    const y = e.clientY - b.top;
    const p = projection(flat, current(), size.w, size.h);
    // Off the globe's disc, the orthographic inverse gives a point on its
    // far side or nothing at all.
    if (!flat && Math.hypot(x - size.w / 2, y - size.h / 2) > p.scale())
      return null;
    const ll = p.invert?.([x, y]);
    if (!ll || Number.isNaN(ll[0])) return null;
    return ll;
  };
  /** What is under the pointer: a dot, then a region, then a country. */
  const hit = (e: PointerEvent | React.MouseEvent): Spot | null => {
    const b = e.currentTarget.getBoundingClientRect();
    const x = e.clientX - b.left;
    const y = e.clientY - b.top;
    const dot = [...drawn.current]
      .reverse()
      .find((d) => (d.x - x) ** 2 + (d.y - y) ** 2 <= Math.max(49, d.r ** 2));
    if (dot) return dot.spot;
    const ll = lonLat(e);
    if (!ll) return null;
    const world =
      (current().zoom >= 1.8 && got("world-50m")) || got("world-110m") || [];
    const c = world.find((a) => a.code && contains(a, ll));
    if (!c) return null;
    const r = drawnRegions.current.has(c.code)
      ? got(`regions/${c.code}`)?.find((a) => contains(a, ll))
      : undefined;
    return r
      ? { kind: "region", code: r.code }
      : { kind: "country", code: c.code };
  };
  const serverName = (id: number) => {
    const s = servers.find((s) => s.id === id);
    return s ? s.name : "a server";
  };
  const describe = (s: Spot): string => {
    if (s.kind === "route") {
      const r = routes.find((r) => routeKey(r) === s.key);
      if (!r) return "";
      const wait = r.first_byte_ms ? ` · ${r.first_byte_ms} ms first byte` : "";
      return `${r.city}, ${country(r.country)} to ${serverName(r.server)} · ${visitors(r.visitors)}${wait}`;
    }
    if (s.kind === "server") {
      const sv = servers.find((x) => x.id === s.id);
      if (!sv) return "";
      const where = sv.city ? ` in ${sv.city}` : "";
      const wait = sv.first_byte_ms
        ? ` · ${sv.first_byte_ms} ms first byte`
        : "";
      return `${sv.name}${where} · ${visitors(sv.visitors)}${wait}`;
    }
    if (s.kind === "place") {
      const pl = places.find((pl) => placeKey(pl) === s.key);
      if (!pl) return "";
      const where = [pl.city, pl.region, country(pl.country)]
        .filter((x, i, all) => x && all.indexOf(x) === i)
        .join(", ");
      return `${where} · ${visitors(pl.visitors)}`;
    }
    if (s.kind === "country") {
      const n = byCountry.get(s.code);
      return `${country(s.code)} · ${n ? visitors(n) : "no visitors"}`;
    }
    const rs = got(`regions/${s.code.slice(0, 2)}`) ?? [];
    const r = rs.find((a) => a.code === s.code);
    if (!r) return "";
    const n = regionCounts(r.country, rs).get(r.code);
    return `${r.name}, ${country(r.country)} · ${n ? visitors(n) : "no visitors"}`;
  };

  const drag = useRef<{
    x: number;
    y: number;
    from: View;
    moved: boolean;
  } | null>(null);
  /** Whether the last press dragged the map, so its click picks nothing. */
  const moved = useRef(false);

  return (
    <div ref={box} className="absolute inset-0">
      <canvas
        ref={wheel}
        tabIndex={0}
        role="img"
        aria-label="Visitors on a map. Drag to turn it, scroll or use + and - to zoom, the arrow keys to move; the list beside it has the same numbers."
        style={{ width: size.w, height: size.h }}
        className="block cursor-grab touch-none active:cursor-grabbing"
        onPointerDown={(e) => {
          e.currentTarget.setPointerCapture(e.pointerId);
          drag.current = {
            x: e.clientX,
            y: e.clientY,
            from: current(),
            moved: false,
          };
        }}
        onPointerMove={(e) => {
          const d = drag.current;
          if (d) {
            const dx = e.clientX - d.x;
            const dy = e.clientY - d.y;
            d.moved ||= Math.abs(dx) + Math.abs(dy) > 3;
            if (!d.moved) return;
            // Degrees per pixel at this zoom.
            const k = flat
              ? 360 / ((size.w / 6.2) * d.from.zoom * 2 * Math.PI)
              : 57.3 / (Math.min(size.w, size.h) * 0.45 * d.from.zoom);
            view.current = {
              zoom: d.from.zoom,
              centre: [
                d.from.centre[0] - dx * k,
                Math.max(-80, Math.min(80, d.from.centre[1] + dy * k)),
              ],
            };
            setTip(null);
            redraw();
            return;
          }
          const s = hit(e);
          if (!same(s, hover)) onHover(s);
          const b = e.currentTarget.getBoundingClientRect();
          const text = s ? describe(s) : "";
          setTip(
            text ? { x: e.clientX - b.left, y: e.clientY - b.top, text } : null,
          );
        }}
        onPointerUp={() => {
          moved.current = !!drag.current?.moved;
          drag.current = null;
        }}
        // A click on a city filters by it; a double click elsewhere zooms
        // in there. The second click of a double click does nothing.
        onClick={(e) => {
          if (moved.current || e.detail > 1) return;
          const s = hit(e);
          const pl =
            s?.kind === "place"
              ? places.find((pl) => placeKey(pl) === s.key)
              : s?.kind === "route"
                ? routes.find((r) => routeKey(r) === s.key)
                : undefined;
          if (pl) onPick(pl);
        }}
        onDoubleClick={(e) => {
          const on = hit(e)?.kind;
          if (on === "place" || on === "route") return;
          const ll = lonLat(e);
          if (ll) zoomTo(current().zoom * 2, ll);
        }}
        onPointerCancel={() => {
          drag.current = null;
        }}
        onPointerLeave={() => {
          setTip(null);
          if (!drag.current && hover) onHover(null);
        }}
        onKeyDown={(e) => {
          const step = 12 / current().zoom;
          const move: Record<string, [number, number]> = {
            ArrowLeft: [-step, 0],
            ArrowRight: [step, 0],
            ArrowUp: [0, step],
            ArrowDown: [0, -step],
          };
          const m = move[e.key];
          if (m) {
            e.preventDefault();
            zoomTo(current().zoom, [
              current().centre[0] + m[0],
              Math.max(-80, Math.min(80, current().centre[1] + m[1])),
            ]);
          } else if (e.key === "+" || e.key === "=") {
            zoomTo(current().zoom * 1.6);
          } else if (e.key === "-") {
            zoomTo(current().zoom / 1.6);
          }
        }}
      />
      <div
        ref={tipEl}
        hidden
        className="pointer-events-none absolute z-10 rounded-ctl border border-line bg-page/90 px-2 py-1 text-xs whitespace-nowrap"
      />
      <div className="absolute top-14 left-4 z-[2] flex flex-col items-center gap-1">
        <ZoomButton
          label="Zoom in"
          onClick={() => zoomTo(current().zoom * 1.6)}
        >
          +
        </ZoomButton>
        <ZoomButton
          label="Zoom out"
          onClick={() => zoomTo(current().zoom / 1.6)}
        >
          −
        </ZoomButton>
        {current().zoom >= DETAIL && (
          <span className="text-[11px] text-mut">regions</span>
        )}
      </div>
    </div>
  );
}

/**
 * The region a city is in: of the regions the location database's name
 * matches (a city and the region around it can share one, Moscow's), or
 * of all if none does, the one whose outline holds it, else the nearest.
 * A coastal city can fall just outside its simplified outline.
 */
function regionOf(rs: Area[], pl: Place): Area | undefined {
  const name = pl.region?.toLowerCase();
  const named = name ? rs.filter((r) => r.name.toLowerCase() === name) : [];
  const among = named.length ? named : rs;
  if (among.length === 1) return among[0];
  const ll: [number, number] = [pl.lon, pl.lat];
  return (
    among.find((r) => contains(r, ll)) ??
    among.reduce<Area | undefined>(
      (best, r) =>
        !best || geoDistance(r.centre, ll) < geoDistance(best.centre, ll)
          ? r
          : best,
      undefined,
    )
  );
}

/** Whether an area's middle is on screen, or the area covers the screen. */
function inView(
  p: GeoProjection,
  ll: [number, number],
  w: number,
  h: number,
  a: Area,
) {
  const q = p(ll);
  if (q && q[0] >= 0 && q[0] <= w && q[1] >= 0 && q[1] <= h) return true;
  const mid = p.invert?.([w / 2, h / 2]);
  return !!mid && contains(a, mid);
}

const visitors = (n: number) =>
  `${count(n)} ${n === 1 ? "visitor" : "visitors"}`;

function ZoomButton({
  label,
  onClick,
  children,
}: {
  label: string;
  onClick: () => void;
  children: string;
}) {
  return (
    <button
      type="button"
      aria-label={label}
      onClick={onClick}
      className="grid size-7 place-items-center rounded-ctl border border-edge bg-page text-[15px] text-sec hover:text-fg"
    >
      {children}
    </button>
  );
}
