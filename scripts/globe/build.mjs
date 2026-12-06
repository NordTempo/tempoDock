// Generates the analytics map's data (web/src/features/analytics/globe/),
// all from Natural Earth (public domain):
//
//   - world-110m.json and world-50m.json: the countries as TopoJSON, from
//     world-atlas, with ISO alpha-2 codes as their IDs (numeric codes map
//     with i18n-iso-countries' codes.json, MIT). The map draws the first
//     whole and the second once zoomed in.
//   - regions/<CC>.json: each country's first-level regions (states,
//     counties, provinces), simplified with mapshaper (run through npx;
//     a tool, not a dependency) to two fifths of their points, fetched when
//     the map zooms in on the country. Properties: n the English name,
//     c the ISO 3166-2 code. Regions since merged are merged (merged), and
//     a few filed under the wrong country are moved (moved) or misnamed
//     renamed (renamed).
//   - centres.ts: a point inside each country's mainland, by ISO code.
//
// Run once, commit the output:
//
//   cd "$(mktemp -d)" && npm pack world-atlas@2 i18n-iso-countries@7 &&
//     for f in *.tgz; do mkdir "${f%.tgz}" && tar xzf "$f" -C "${f%.tgz}"; done &&
//     curl -LO https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/geojson/ne_10m_admin_1_states_provinces.geojson
//   node scripts/globe/build.mjs <that dir>/world-atlas-*/package \
//     <that dir>/i18n-iso-countries-*/package/codes.json \
//     <that dir>/ne_10m_admin_1_states_provinces.geojson
import { execFileSync } from "node:child_process";
import { createRequire } from "node:module";
import { mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const [atlas, codesFile, admin1] = process.argv.slice(2);
if (!atlas || !codesFile || !admin1) {
  console.error("usage: node scripts/globe/build.mjs <world-atlas dir> <codes.json> <admin-1 geojson>");
  process.exit(2);
}
const out = join(dirname(fileURLToPath(import.meta.url)), "../../web/src/features/analytics/globe");
// The UI's own d3-geo and topojson-client.
const web = createRequire(join(out, "../../../../package.json"));
const { geoContains } = web("d3-geo");
const { feature, mergeArcs } = web("topojson-client");

const alpha2 = new Map(JSON.parse(readFileSync(codesFile, "utf8")).map(([a2, , num]) => [num, a2]));
const named = { Kosovo: "XK" };

// The world: world-atlas's countries with alpha-2 IDs and no properties
// (the UI names countries itself), and without its land object.
for (const res of ["110m", "50m"]) {
  const topo = JSON.parse(readFileSync(join(atlas, `countries-${res}.json`), "utf8"));
  delete topo.objects.land;
  topo.objects.countries.geometries = topo.objects.countries.geometries.map((g) => {
    const { properties, ...rest } = g;
    return { ...rest, id: alpha2.get(g.id) ?? named[properties?.name] ?? "" };
  });
  moveCrimea(topo);
  writeFileSync(join(out, `world-${res}.json`), JSON.stringify(topo));
}

// merged are regions Natural Earth still draws apart that have since
// become one, by country: the new region's ISO 3166-2 code, name and
// the old regions' names.
const merged = {
  NO: [
    ["NO-34", "Innlandet", ["Hedmark", "Oppland"]],
    ["NO-42", "Agder", ["Aust-Agder", "Vest-Agder"]],
    ["NO-46", "Vestland", ["Hordaland", "Sogn og Fjordane"]],
    ["NO-50", "Trøndelag", ["Nord-Trøndelag", "Sør-Trøndelag"]],
  ],
};
const merges = Object.entries(merged)
  .flatMap(([cc, list]) =>
    list.map(
      ([code, name, old]) =>
        `if (iso_a2 == ${JSON.stringify(cc)} && ${JSON.stringify(old)}.indexOf(name) >= 0) { n = ${JSON.stringify(name)}; c = ${JSON.stringify(code)} }`,
    ),
  )
  .join("; ");

// renamed are regions whose English name Natural Earth has wrong, by
// ISO 3166-2 code.
const renamed = { "RU-ALT": "Altai Krai" };
const renames = Object.entries(renamed)
  .map(([code, name]) => `if (iso_3166_2 == ${JSON.stringify(code)}) { n = ${JSON.stringify(name)} }`)
  .join("; ");

// moved are regions Natural Earth files under the country that controls
// them, by ISO 3166-2 code: the map files them under the country the code
// names, as the location database does.
const moved = ["UA-43", "UA-40"];
const moves = `if (${JSON.stringify(moved)}.indexOf(iso_3166_2) >= 0) { iso_a2 = iso_3166_2.slice(0, 2) }`;

/**
 * Moves Crimea's polygon from Russia's outline to Ukraine's, so the
 * countries agree with the regions (moved) and the location database.
 */
function moveCrimea(topo) {
  const geoms = topo.objects.countries.geometries;
  const ru = geoms.find((g) => g.id === "RU");
  const ua = geoms.find((g) => g.id === "UA");
  const polys = ru.type === "MultiPolygon" ? ru.arcs : [ru.arcs];
  const k = polys.findIndex((arcs) =>
    geoContains(feature(topo, { type: "Polygon", arcs }), [34.1, 44.95]),
  );
  if (k < 0) throw new Error("Crimea isn't one of Russia's polygons");
  const merged = mergeArcs(topo, [ua, { type: "Polygon", arcs: polys[k] }]);
  ua.type = merged.type;
  ua.arcs = merged.arcs;
  ru.arcs = polys.filter((_, i) => i !== k);
}

// Regions: one TopoJSON file per country, simplified together so that
// neighbours keep their shared borders.
const regions = join(out, "regions");
rmSync(regions, { recursive: true, force: true });
mkdirSync(regions);
execFileSync(
  "npx",
  [
    "-y",
    "mapshaper@0.6.102",
    "-i",
    admin1,
    "-filter",
    'iso_a2 && iso_a2 != "-1" && iso_a2 != "-99"',
    "-each",
    `n = name_en || name; c = iso_3166_2; ${renames}; ${moves}; ${merges}`,
    "-dissolve",
    "c",
    "copy-fields=n,iso_a2",
    "-simplify",
    "40%",
    "weighted",
    "keep-shapes",
    "-split",
    "iso_a2",
    "-filter-fields",
    "n,c",
    "-o",
    `${regions}/`,
    "format=topojson",
    "singles",
    "quantization=30000",
  ],
  { stdio: "inherit" },
);
// Each file's one object is named "regions", whatever the country. A
// country across the antimeridian is quantized over the whole globe, so
// its points snap to a coarser grid, where a small island can fold over
// itself: no arc may cross itself.
for (const f of readdirSync(regions)) {
  const topo = JSON.parse(readFileSync(join(regions, f), "utf8"));
  const [obj] = Object.values(topo.objects);
  topo.objects = { regions: obj };
  dedupe(topo);
  const crossed = topo.arcs.filter(crosses).length;
  if (crossed) throw new Error(`${f}: ${crossed} arcs cross themselves; raise the quantization`);
  writeFileSync(join(regions, f), JSON.stringify(topo));
}

/**
 * Points a quantized topology's references to a duplicate arc (the same
 * points, either way round) at its first copy, so the border two regions
 * draw with copies of one edge counts as shared, not as their country's
 * outline. The copies stay, unused, so no arc is renumbered.
 */
function dedupe(topo) {
  const first = new Map();
  const to = topo.arcs.map((arc, i) => {
    let x = 0;
    let y = 0;
    const pts = arc.map(([dx, dy]) => `${(x += dx)},${(y += dy)}`);
    const key = pts.join(" ");
    const back = pts.toReversed().join(" ");
    if (first.has(key)) return first.get(key);
    if (first.has(back)) return ~first.get(back);
    first.set(key, i);
    return i;
  });
  const ring = (r) => r.map((a) => (a < 0 ? ~to[~a] : to[a]));
  for (const g of topo.objects.regions.geometries) {
    if (g.type === "Polygon") g.arcs = g.arcs.map(ring);
    if (g.type === "MultiPolygon") g.arcs = g.arcs.map((p) => p.map(ring));
  }
}

/** Whether a quantized arc's edges cross each other. */
function crosses(arc) {
  let x = 0;
  let y = 0;
  const pts = arc.map(([dx, dy]) => [(x += dx), (y += dy)]);
  const side = (p, q, r) => Math.sign((q[0] - p[0]) * (r[1] - p[1]) - (q[1] - p[1]) * (r[0] - p[0]));
  const cut = (a, b, c, d) => side(a, b, c) * side(a, b, d) < 0 && side(c, d, a) * side(c, d, b) < 0;
  const n = pts.length;
  for (let i = 0; i < n - 1; i++) {
    for (let j = i + 2; j < n - 1; j++) {
      if (cut(pts[i], pts[i + 1], pts[j], pts[j + 1])) return true;
    }
  }
  return false;
}

/** A TopoJSON file's polygons as rings of [lon, lat], per geometry. */
function polygons(file, object) {
  const topo = JSON.parse(readFileSync(join(atlas, file), "utf8"));
  const { scale, translate } = topo.transform;
  const arcs = topo.arcs.map((a) => {
    let x = 0;
    let y = 0;
    return a.map(([dx, dy]) => {
      x += dx;
      y += dy;
      return [x * scale[0] + translate[0], y * scale[1] + translate[1]];
    });
  });
  const ring = (ids) =>
    ids.flatMap((i, k) => {
      const a = i < 0 ? arcs[~i].slice().reverse() : arcs[i];
      return k ? a.slice(1) : a;
    });
  return topo.objects[object].geometries.map((g) => ({
    id: g.id,
    name: g.properties?.name,
    polys: (g.type === "Polygon" ? [g.arcs] : g.type === "MultiPolygon" ? g.arcs : []).map(
      (p) => p.map(ring),
    ),
  }));
}

/** Whether a point is inside a ring (even-odd). */
function inside(ring, [x, y]) {
  let in_ = false;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) {
    const [xi, yi] = ring[i];
    const [xj, yj] = ring[j];
    if (yi > y !== yj > y && x < ((xj - xi) * (y - yi)) / (yj - yi) + xi) in_ = !in_;
  }
  return in_;
}

/** The distance from a point to a ring's nearest edge. */
function edgeDistance(ring, [x, y]) {
  let best = Infinity;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) {
    const [x0, y0] = ring[j];
    const [x1, y1] = ring[i];
    const dx = x1 - x0;
    const dy = y1 - y0;
    const t = dx || dy ? Math.max(0, Math.min(1, ((x - x0) * dx + (y - y0) * dy) / (dx * dx + dy * dy))) : 0;
    best = Math.min(best, Math.hypot(x - x0 - t * dx, y - y0 - t * dy));
  }
  return best;
}

/** The point inside a ring farthest from its edges, on a grid refined twice. */
function farthestInside(ring) {
  const xs = ring.map((p) => p[0]);
  const ys = ring.map((p) => p[1]);
  let [x0, x1, y0, y1] = [Math.min(...xs), Math.max(...xs), Math.min(...ys), Math.max(...ys)];
  let best = null;
  for (let round = 0; round < 3; round++) {
    const step = Math.max(x1 - x0, y1 - y0) / 40;
    for (let x = x0; x <= x1; x += step) {
      for (let y = y0; y <= y1; y += step) {
        if (!inside(ring, [x, y])) continue;
        const d = edgeDistance(ring, [x, y]);
        if (!best || d > best.d) best = { x, y, d };
      }
    }
    if (!best) break;
    [x0, x1, y0, y1] = [best.x - 2 * step, best.x + 2 * step, best.y - 2 * step, best.y + 2 * step];
  }
  return best ? [best.x, best.y] : ring[0];
}

// Centres: the area-weighted centre of each country's largest polygon
// (its mainland), areas measured with longitude shrunk by latitude; when
// that is outside it or near its edge, the point inside it farthest from
// its edges.
const centres = {};
// Some territories share their country's code (Ashmore and Cartier
// Islands are AU's 036): the largest polygon of any of them wins.
const areas = {};
for (const c of polygons("countries-50m.json", "countries")) {
  const code = alpha2.get(c.id) ?? named[c.name];
  if (!code) continue;
  let best = null;
  for (const [ring] of c.polys) {
    // A ring cut at the antimeridian (Russia's, Fiji's) continues east of
    // 180 instead of jumping back to -180.
    const xs = ring.map((p) => p[0]);
    const wraps = Math.max(...xs) - Math.min(...xs) > 180;
    const outer = wraps ? ring.map(([x, y]) => [x < 0 ? x + 360 : x, y]) : ring;
    const mid = outer.reduce((s, p) => s + p[1], 0) / outer.length;
    const k = Math.cos((mid * Math.PI) / 180);
    let a = 0;
    let cx = 0;
    let cy = 0;
    for (let i = 0, j = outer.length - 1; i < outer.length; j = i++) {
      const [x0, y0] = [outer[j][0] * k, outer[j][1]];
      const [x1, y1] = [outer[i][0] * k, outer[i][1]];
      const f = x0 * y1 - x1 * y0;
      a += f;
      cx += (x0 + x1) * f;
      cy += (y0 + y1) * f;
    }
    if (a === 0) continue;
    if (!best || Math.abs(a) > Math.abs(best.a)) {
      // A bent mainland's centre can fall outside it or on its edge
      // (Norway's is on the Swedish border): then the point inside it
      // farthest from its edges.
      const scaled = outer.map(([x, y]) => [x * k, y]);
      const c = [cx / (3 * a), cy / (3 * a)];
      const far = farthestInside(scaled);
      const [x, y] =
        inside(scaled, c) && edgeDistance(scaled, c) >= edgeDistance(scaled, far) / 2 ? c : far;
      best = { a, x: x / k, y };
    }
  }
  if (!best || Math.abs(best.a) <= (areas[code] ?? 0)) continue;
  areas[code] = Math.abs(best.a);
  const lon = best.x > 180 ? best.x - 360 : best.x;
  centres[code] = [Math.round(best.y * 10) / 10, Math.round(lon * 10) / 10];
}
const sorted = Object.keys(centres).sort();
writeFileSync(
  join(out, "centres.ts"),
  `// Generated by scripts/globe/build.mjs from Natural Earth (public domain); do not edit.

/** A point inside each country's mainland, [latitude, longitude], by ISO code. */
export const centres: Readonly<Record<string, readonly [number, number]>> = {
${sorted.map((k) => `  ${k}: [${centres[k][0]}, ${centres[k][1]}],`).join("\n")}
};
`,
);
console.error(`centres: ${sorted.length} countries; regions: ${readdirSync(regions).length} countries`);
