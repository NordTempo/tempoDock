import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { api, body } from "../../api/client";
import { useIsOperator } from "../../data/queries";
import {
  type AnalyticsRow,
  type Filter,
  filterParam,
  type Place,
  type Route,
  type SiteServer,
  type StatsRange,
  useBreakdown,
} from "./data";
import Globe, {
  FAST,
  type MapMode,
  placeKey,
  routeKey,
  SLOW,
  type Spot,
  shade,
  speed,
} from "./globe/Globe";
import { count, country } from "./parts";
import { rangeQuery } from "./ranges";

// A site's Globe view (ADR 0117): its visitors on a globe or a flat map,
// with the servers that answered them and how fast (Servers, ADR 0118),
// as cities (Visitors) or shaded countries and regions (Areas), with the
// top ones listed beside it. Hovering one lights it in both; clicking a
// city or a listed country filters by it.

/**
 * The cities a site's visitors were in, with their coordinates. Here and
 * not in data.ts, which every page loads: only this view asks.
 */
const usePlaces = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  useQuery({
    queryKey: [
      "analytics",
      "places",
      project,
      site,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/places", {
          params: {
            path: { project, site },
            query: { ...rangeQuery(range), filter: filters.map(filterParam) },
          },
        }),
      ).then((p) => p.places),
    placeholderData: keepPreviousData,
  });

/**
 * Which servers answered the site's visitors, city by city, and how
 * fast; here for the same reason as usePlaces.
 */
const useServers = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  enabled: boolean,
) =>
  useQuery({
    enabled,
    queryKey: [
      "analytics",
      "servers",
      project,
      site,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/servers", {
          params: {
            path: { project, site },
            query: { ...rangeQuery(range), filter: filters.map(filterParam) },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

/** speed's text colours. */
const SPEED_TEXT = {
  ok: "text-ok",
  warn: "text-warn",
  fail: "text-fail",
  none: "text-mut",
} as const;

/** Rows the list beside the map shows; the map has them all. */
const LISTED = 14;
/** Rows each "Show more" adds, so a long list grows only on request. */
const MORE = 100;

export function GlobeView({
  project,
  site,
  range,
  filters,
  onPick,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
  onPick: (dimension: string, row: AnalyticsRow) => void;
}) {
  const [mode, setMode] = useState<MapMode>("visitors");
  const [flat, setFlat] = useState(false);
  const [hover, setHover] = useState<Spot | null>(null);
  const countries = useBreakdown(
    project,
    site,
    range,
    filters,
    "country",
    true,
    250,
  );
  const places = usePlaces(project, site, range, filters);
  // Only Servers draws them; the other modes don't wait on or fail with them.
  const servers = useServers(project, site, range, filters, mode === "servers");
  const error =
    countries.error ??
    places.error ??
    (mode === "servers" ? servers.error : null);
  // While a new range loads, the map keeps the last one's cities; they
  // aren't the new range's, so clicking one doesn't filter.
  const pickPlace = (p: Place) => {
    if (
      places.isPlaceholderData ||
      (mode === "servers" && servers.isPlaceholderData)
    )
      return;
    onPick("city", { value: p.city, visitors: p.visitors, count: p.visitors });
  };
  const list =
    mode === "servers" ? (
      <ServersSide
        routes={servers.data?.routes ?? []}
        servers={servers.data?.servers ?? []}
        loading={servers.isPending}
        hover={hover}
        onHover={setHover}
        onPlace={pickPlace}
      />
    ) : (
      <Side
        mode={mode}
        countries={countries.data ?? []}
        places={places.data ?? []}
        loading={places.isPending}
        hover={hover}
        onHover={setHover}
        onCountry={(row) => onPick("country", row)}
        onPlace={pickPlace}
      />
    );
  return (
    <div className="flex flex-col gap-3">
      <div className="relative -mx-4 h-[min(72vh,820px)] min-h-[420px] overflow-hidden border-y border-line bg-page sm:-mx-7">
        <Globe
          countries={countries.data ?? []}
          places={places.data ?? []}
          routes={servers.data?.routes ?? []}
          servers={servers.data?.servers ?? []}
          mode={mode}
          flat={flat}
          hover={hover}
          onHover={setHover}
          onPick={pickPlace}
        />
        <div className="absolute top-3.5 left-4 z-[2] flex flex-wrap items-center gap-2 text-xs">
          <fieldset className="seg" aria-label="Show">
            {(
              [
                ["visitors", "Visitors"],
                ["areas", "Areas"],
                ["servers", "Servers"],
              ] as const
            ).map(([m, label]) => (
              <button
                key={m}
                type="button"
                aria-pressed={mode === m}
                onClick={() => setMode(m)}
              >
                {label}
              </button>
            ))}
          </fieldset>
          <fieldset className="seg" aria-label="Map">
            <button
              type="button"
              aria-pressed={flat}
              onClick={() => setFlat(true)}
            >
              Flat
            </button>
            <button
              type="button"
              aria-pressed={!flat}
              onClick={() => setFlat(false)}
            >
              Globe
            </button>
          </fieldset>
          {error && <span className="text-fail">{error.message}</span>}
        </div>
        <div className="absolute top-3.5 right-4 z-[2] hidden max-h-[calc(100%-90px)] w-[290px] overflow-auto rounded-ctl border border-line bg-page/80 px-3 py-2.5 lg:block">
          {list}
        </div>
        {mode === "servers" && (
          <div className="absolute bottom-4 left-4 z-[2] flex flex-wrap items-center gap-x-3 gap-y-1 rounded-ctl border border-line bg-page/80 px-2.5 py-1.5 text-xs text-mut">
            <span>
              <i className="mr-1 inline-block size-2 rounded-full bg-ok" />
              under {FAST} ms
            </span>
            <span>
              <i className="mr-1 inline-block size-2 rounded-full bg-warn" />
              {FAST} to {SLOW} ms
            </span>
            <span>
              <i className="mr-1 inline-block size-2 rounded-full bg-fail" />
              over {SLOW} ms
            </span>
            <span className="text-off">· median wait for the first byte</span>
          </div>
        )}
        {mode === "areas" && (
          <div className="absolute bottom-4 left-4 z-[2] flex items-center gap-2 rounded-ctl border border-line bg-page/80 px-2.5 py-1.5 text-xs text-mut">
            fewer
            <i
              className="inline-block h-2 w-16 rounded-xs"
              style={{
                background: `linear-gradient(90deg, ${shade(0)}, ${shade(1)})`,
              }}
            />
            more visitors
            <span className="text-off">
              · zoom in for regions, shaded within their country
            </span>
          </div>
        )}
      </div>
      <div className="lg:hidden">{list}</div>
      <p className="text-xs text-faint">
        Locations:{" "}
        <a href="https://db-ip.com" target="_blank" rel="noreferrer">
          IP Geolocation by DB-IP
        </a>{" "}
        (CC BY 4.0). Map: Natural Earth.
      </p>
    </div>
  );
}

/** The top cities (Visitors), or countries and regions (Areas). */
function Side({
  mode,
  countries,
  places,
  loading,
  hover,
  onHover,
  onCountry,
  onPlace,
}: {
  mode: MapMode;
  countries: AnalyticsRow[];
  places: Place[];
  loading: boolean;
  hover: Spot | null;
  onHover: (s: Spot | null) => void;
  onCountry: (row: AnalyticsRow) => void;
  onPlace: (p: Place) => void;
}) {
  // The list shows the top cities, more on request, up to all of them:
  // the map's dots can't be reached from the keyboard.
  const [shown, setShown] = useState(LISTED);
  if (mode === "visitors") {
    if (loading) {
      return (
        <>
          <Head label="Cities" />
          <p className="py-1 text-sm text-mut">Loading cities</p>
        </>
      );
    }
    if (places.length === 0) {
      return (
        <>
          <Head label="Cities" />
          <p className="py-1 text-sm text-mut">
            No cities in this range yet. The map shows countries until it has
            them.
          </p>
        </>
      );
    }
    return (
      <>
        <Head label="Cities" />
        {places.slice(0, shown).map((p) => {
          const key = placeKey(p);
          return (
            <Row
              key={key}
              label={p.city}
              sub={country(p.country)}
              value={p.visitors}
              on={hover?.kind === "place" && hover.key === key}
              onHover={(on) => onHover(on ? { kind: "place", key } : null)}
              onClick={() => onPlace(p)}
            />
          );
        })}
        {places.length > shown && (
          <button
            type="button"
            className="mt-1 text-xs text-mut hover:text-fg"
            onClick={() => setShown(shown + MORE)}
          >
            Show {count(Math.min(MORE, places.length - shown))} more
          </button>
        )}
      </>
    );
  }
  // Regions as the location database names them, from the cities.
  const regions = new Map<
    string,
    { country: string; name: string; n: number }
  >();
  for (const p of places) {
    if (!p.region) continue;
    const k = `${p.country}|${p.region}`;
    const r = regions.get(k) ?? { country: p.country, name: p.region, n: 0 };
    r.n += p.visitors;
    regions.set(k, r);
  }
  const top = [...regions.values()].sort((a, b) => b.n - a.n).slice(0, 6);
  return (
    <>
      <Head label="Countries" />
      {countries.slice(0, 8).map((r) => (
        <Row
          key={r.value}
          label={country(r.value)}
          value={r.visitors}
          on={hover?.kind === "country" && hover.code === r.value}
          onHover={(on) =>
            onHover(on ? { kind: "country", code: r.value } : null)
          }
          onClick={() => onCountry(r)}
        />
      ))}
      {top.length > 0 && (
        <>
          <Head label="Regions" />
          {top.map((r) => (
            <Row
              key={`${r.country}|${r.name}`}
              label={r.name}
              sub={country(r.country)}
              value={r.n}
            />
          ))}
        </>
      )}
    </>
  );
}

function Head({
  label,
  right = "visitors",
}: {
  label: string;
  right?: string;
}) {
  return (
    <h3 className="mt-1 flex justify-between text-sm font-semibold first:mt-0">
      {label}
      <span className="font-normal text-mut">{right}</span>
    </h3>
  );
}

/** A listed place: hovering it lights it on the map, clicking filters. */
function Row({
  label,
  sub,
  value,
  wait,
  on,
  onHover,
  onClick,
}: {
  label: string;
  sub?: string;
  value: number;
  /** A median wait for the first byte, shown after value. */
  wait?: number;
  on?: boolean;
  onHover?: (on: boolean) => void;
  onClick?: () => void;
}) {
  const inner = (
    <>
      <span className="min-w-0 truncate">
        {label}
        {sub && <span className="text-mut"> · {sub}</span>}
      </span>
      <span className="flex shrink-0 gap-2 tabular-nums">
        {count(value)}
        {wait !== undefined && (
          <span
            className={`w-16 text-right whitespace-nowrap ${SPEED_TEXT[speed(wait)]}`}
          >
            {wait ? `${count(wait)} ms` : "n/a"}
          </span>
        )}
      </span>
    </>
  );
  const cls = `flex min-h-[28px] w-full items-center justify-between gap-3 rounded-ctl px-1 text-left text-sm ${on ? "bg-sel" : ""}`;
  return onClick ? (
    <button
      type="button"
      className={`${cls} hover:bg-sel`}
      onPointerEnter={() => onHover?.(true)}
      onPointerLeave={() => onHover?.(false)}
      onFocus={() => onHover?.(true)}
      onBlur={() => onHover?.(false)}
      onClick={onClick}
    >
      {inner}
    </button>
  ) : (
    <div
      className={cls}
      onPointerEnter={() => onHover?.(true)}
      onPointerLeave={() => onHover?.(false)}
    >
      {inner}
    </div>
  );
}

/**
 * The servers that answered, with their visitors and median wait for the
 * first byte; the slowest places; and, when a busy place waits long, a
 * nudge to run a server nearer it (operators get the link).
 */
function ServersSide({
  routes,
  servers,
  loading,
  hover,
  onHover,
  onPlace,
}: {
  routes: Route[];
  servers: SiteServer[];
  loading: boolean;
  hover: Spot | null;
  onHover: (s: Spot | null) => void;
  onPlace: (p: Place) => void;
}) {
  const operator = useIsOperator();
  if (loading) {
    return (
      <>
        <Head label="Servers" right="visitors · first byte" />
        <p className="py-1 text-sm text-mut">Loading servers</p>
      </>
    );
  }
  if (servers.length === 0) {
    return (
      <>
        <Head label="Servers" right="visitors · first byte" />
        <p className="py-1 text-sm text-mut">
          No server timings in this range yet. Page loads report which server
          answered and how fast from now on.
        </p>
      </>
    );
  }
  const total = servers.reduce((n, s) => n + s.visitors, 0);
  // Places big enough to matter: 2% of the visitors, and at least two.
  const busy = routes.filter(
    (r) => r.first_byte_ms > 0 && r.visitors >= Math.max(2, total * 0.02),
  );
  const slowest = [...busy]
    .sort((a, b) => b.first_byte_ms - a.first_byte_ms)
    .slice(0, 5);
  const worst = slowest.find(
    (r) => speed(r.first_byte_ms) === "fail" && r.visitors >= total * 0.05,
  );
  return (
    <>
      <Head label="Servers" right="visitors · first byte" />
      {servers.map((s) => (
        <Row
          key={s.id}
          label={s.removed ? "A removed server" : s.name}
          sub={s.city ? `${s.city}, ${country(s.country ?? "")}` : undefined}
          value={s.visitors}
          wait={s.first_byte_ms}
          on={hover?.kind === "server" && hover.id === s.id}
          onHover={(on) => onHover(on ? { kind: "server", id: s.id } : null)}
        />
      ))}
      {slowest.length > 0 && (
        <>
          <Head label="Slowest places" right="visitors · first byte" />
          {slowest.map((r) => {
            const key = routeKey(r);
            return (
              <Row
                key={key}
                label={r.city}
                sub={country(r.country)}
                value={r.visitors}
                wait={r.first_byte_ms}
                on={hover?.kind === "route" && hover.key === key}
                onHover={(on) => onHover(on ? { kind: "route", key } : null)}
                onClick={() => onPlace(r)}
              />
            );
          })}
        </>
      )}
      {worst && (
        <p className="mt-2 text-sm text-sec">
          Visitors in {country(worst.country)} wait {count(worst.first_byte_ms)}{" "}
          ms for a page's first byte. A server nearer them would cut that.{" "}
          {operator && <Link to="/console/servers">Add a server</Link>}
        </p>
      )}
    </>
  );
}
