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
import { useResizeObserver } from "../../ui/hooks";
import { Icon } from "../../ui/icons";
import { Button, StateText } from "../../ui/kit";
import { serviceState } from "../../ui/status";
import { MapDrawing, serviceIcon, toMapService } from "./MapDrawing";
import { layoutServices, type MapService } from "./mapLayout";

const none: ServiceLink[] = [];
const nowhere: MapService[] = [];

/** Services and lines a map can hold and still be read, and laid out at once. */
const mapHolds = 250;

const names = (links: readonly ServiceLink[]) =>
  links.map((l) => `${l.to} (${(l.variables ?? []).join(", ")})`).join(", ");

/**
 * An environment's services and how they connect, as their variables
 * say: a line per service using another, which it lights up when pointed
 * at. On a phone, or with more than a map can hold, a list instead. To
 * someone who can't list variables it's the services without lines.
 */
export function ServiceMap({ env }: { env: EnvironmentView }) {
  const { environment, services } = env;
  const { data, error } = useQuery(
    queries.serviceLinks({
      project: environment.project,
      environment: environment.name,
    }),
  );
  const links = data ?? none;
  // Stays the same array while only states and usage change.
  const { data: places = nowhere } = useQuery({
    ...queries.overview(environment.project),
    select: (o) =>
      o.environments
        .find((e) => e.environment.name === environment.name)
        ?.services.map(toMapService),
  });
  const own = useMemo(() => links.filter((l) => l.from), [links]);
  const shared = links.filter((l) => !l.from);
  const drawn = services.length + own.length <= mapHolds;
  const hidden = error instanceof ApiError && error.status === 403;
  const note =
    shared.length > 0 ? `Shared variables point at ${names(shared)}.` : "";
  return (
    <>
      {drawn && (
        <Lines
          services={services}
          places={places}
          links={own}
          known={!!data}
          note={note}
        />
      )}
      <div className={drawn ? "sm:hidden" : ""}>
        <List services={services} links={own} />
        {note && <p className="mt-2 text-xs text-mut">{note}</p>}
      </div>
      {error && !hidden && (
        <p className="text-xs text-mut">
          Couldn't load what uses what: {error.message}
        </p>
      )}
    </>
  );
}

function Lines({
  services,
  places,
  links,
  known,
  note,
}: {
  services: readonly ServiceView[];
  places: readonly MapService[];
  links: readonly ServiceLink[];
  /** Whether `links` are here, so that a service without any has none. */
  known: boolean;
  /** What the line under the map says while no service is pointed at. */
  note: string;
}) {
  const [pointed, setPointed] = useState<string>();
  const [focused, setFocused] = useState<string>();
  const lit = pointed ?? focused;
  const [width, setWidth] = useState(0);
  const box = useResizeObserver<HTMLDivElement>((el) =>
    setWidth(el.clientWidth),
  );
  const layout = useMemo(() => layoutServices(places, links), [places, links]);
  const said = (name: string) => {
    if (!known) return "";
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
      <div ref={box} className="overflow-x-auto">
        <MapDrawing
          services={services}
          links={links}
          layout={layout}
          width={width}
          gap={[72, 220]}
          row={46}
          lit={lit}
          onPoint={setPointed}
          onFocus={setFocused}
          describe={said}
        />
      </div>
      {/* Each text has the same place, which is as tall as the longest. */}
      <div className="mt-6 grid min-h-5 text-xs text-mut">
        {[undefined, ...layout.places.keys()].map((name) => (
          <p
            key={name ?? ""}
            className={`[grid-area:1/1] ${name === lit ? "" : "invisible"}`}
          >
            {name && known ? `${name} ${said(name)}` : note}
          </p>
        ))}
      </div>
    </div>
  );
}

/** Rows the list starts with. */
const firstRows = 100;

/** The services as rows: what each is, uses and is doing. */
function List({
  services,
  links,
}: {
  services: readonly ServiceView[];
  links: readonly ServiceLink[];
}) {
  const org = useOrg();
  const [all, setAll] = useState(false);
  return (
    <>
      <ul className="border-t border-line">
        {services.slice(0, all ? undefined : firstRows).map((s) => {
          const { name } = s.service;
          const uses = links.filter((l) => l.from === name).map((l) => l.to);
          return (
            <li key={s.service.id} className="border-b border-line">
              <Link
                to="/$org/$project/$environment/$service"
                params={{ org, ...serviceRef(s.service) }}
                className="flex items-center gap-2.5 py-2.5 no-underline"
              >
                <Icon
                  name={serviceIcon(s, links)}
                  size={15}
                  className="shrink-0 text-mut"
                />
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">{name}</span>
                  {uses.length > 0 && (
                    <span className="block text-xs text-mut">
                      uses {uses.join(", ")}
                    </span>
                  )}
                </span>
                {s.service.staged === "archive" && (
                  <span className="text-xs text-mut">archive staged</span>
                )}
                <StateText state={serviceState(s)} />
              </Link>
            </li>
          );
        })}
      </ul>
      {!all && services.length > firstRows && (
        <Button small onClick={() => setAll(true)}>
          Show all {services.length}
        </Button>
      )}
    </>
  );
}
