import { useSuspenseQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { queries, serviceRef } from "../../data/queries";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { plural } from "../../ui/format";
import { useChanged, useLinkedTarget } from "../../ui/hooks";
import { EnvironmentSection } from "./EnvironmentSection";
import { firstPulls, listEnvironments } from "./environmentList";
import { toMapService } from "./MapDrawing";
import { Mark } from "./Mark";
import { countNeeds } from "./needs";
import { useNeeds } from "./Problems";
import { isSmall, startOpen } from "./startOpen";

/** Services times environments past which the page has a filter. */
const filterPast = 12;

type Opened = Readonly<Record<string, boolean>>;

/** What was opened and closed on each project's page, until a reload. */
const kept = new Map<string, Opened>();

const sectionId = (environment: string) => `environment-${environment}`;

/**
 * Every environment of a project, a line each that opens to its services;
 * `named`, the one in the address, starts open and in view. Key it by
 * both.
 */
export function Environments({
  project,
  named,
}: {
  project: string;
  named: string | undefined;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const { environments } = useSuspenseQuery(queries.overview(project)).data;
  const needs = useNeeds(project);
  const [opened, setOpened] = useState<Opened>(() => ({
    ...kept.get(project),
    ...(named && { [named]: true }),
  }));
  const [found, setFound] = useState<Opened>({});
  const [text, setText] = useState("");
  const [onlyNeeds, setOnlyNeeds] = useState(false);
  const [allPulls, setAllPulls] = useState(false);
  const filter = useRef<HTMLInputElement>(null);

  const need = countNeeds(needs);
  if (useChanged(need) && need === 0) setOnlyNeeds(false);
  useLinkedTarget(named, (name) =>
    document.getElementById(sectionId(name))?.scrollIntoView(),
  );

  const previews = environments.filter((e) => e.environment.preview).length;
  const services = new Set(
    environments.flatMap((e) => e.services.map((s) => s.service.name)),
  ).size;
  const filters = services * environments.length > filterPast;
  const wanted = filters ? text.trim() : "";
  const searching = onlyNeeds || wanted !== "";
  const { lasting, pulls } = listEnvironments({
    environments,
    needs,
    isData: (s) => toMapService(s).data,
    text: wanted,
    onlyNeeds,
  });
  const small = isSmall(environments);
  const atFirst = startOpen(environments, named);
  const isOpen = (name: string) =>
    searching ? (found[name] ?? true) : (opened[name] ?? atFirst.has(name));
  const toggle = (name: string) => {
    const now = { [name]: !isOpen(name) };
    if (searching) return setFound({ ...found, ...now });
    kept.set(project, { ...opened, ...now });
    setOpened({ ...opened, ...now });
  };
  const shownPulls =
    searching || allPulls ? pulls : firstPulls(pulls, (l) => isOpen(l.name));

  const watched = [...lasting, ...pulls]
    .flatMap((l) => l.services)
    .find((s) => s.view.deploying)?.view.service;
  useShortcuts([
    ...(filters
      ? [{ key: "/", label: "filter", run: () => filter.current?.focus() }]
      : []),
    ...(watched
      ? [
          {
            key: "w",
            label: "watch deploy",
            run: () =>
              navigate({
                to: "/$org/$project/$environment/$service",
                params: { org, ...serviceRef(watched) },
              }),
          },
        ]
      : []),
    ...Array.from({ length: 9 }, (_, i) => ({
      key: String(i + 1),
      run: () =>
        document
          .querySelectorAll<HTMLElement>("[data-needs] button[aria-expanded]")
          [i]?.click(),
    })),
  ]);

  const section = (line: (typeof lasting)[number]) => (
    <EnvironmentSection
      key={line.view.environment.id}
      id={sectionId(line.name)}
      line={line}
      open={isOpen(line.name)}
      onToggle={() => toggle(line.name)}
      small={small}
      watched={watched?.id}
    />
  );
  const list = "border-b border-line empty:hidden";
  const projects = needs.filter((n) => !n.environment);
  return (
    <>
      <div className="flex min-h-[31px] flex-wrap items-center justify-between gap-x-4 gap-y-2 text-mut">
        <div className="flex items-center gap-2">
          {projects.length > 0 && (
            <Mark
              of={project}
              needs={projects}
              state={{ tone: "ok", label: "" }}
            />
          )}
          <p>
            {[
              plural(services, "service"),
              plural(environments.length - previews, "environment"),
              previews > 0 && plural(previews, "pull request"),
            ]
              .filter(Boolean)
              .join(", ")}
            {need > 0 && (
              <>
                {" · "}
                <button
                  type="button"
                  aria-pressed={onlyNeeds}
                  onClick={() => {
                    setOnlyNeeds(!onlyNeeds);
                    setFound({});
                  }}
                  className="text-warn underline-offset-3 hover:underline aria-pressed:underline"
                >
                  {need} {need === 1 ? "needs" : "need"} you
                </button>
              </>
            )}
          </p>
        </div>
        {filters && (
          <input
            ref={filter}
            type="search"
            aria-label="Filter services"
            placeholder="Filter by service, PR or address"
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              setFound({});
            }}
            className="h-[31px] w-[260px] rounded-ctl border border-field px-2.5 text-ctl max-md:w-full"
          />
        )}
      </div>
      <div className={list}>{lasting.map(section)}</div>
      {pulls.length > 0 && (
        <section aria-labelledby="pull-requests">
          <h2 id="pull-requests" className="mt-3 mb-2.5 text-sm font-semibold">
            Pull requests{" "}
            <span className="ml-1 font-normal text-mut">{pulls.length}</span>
          </h2>
          <div className={list}>{shownPulls.map(section)}</div>
          {shownPulls.length < pulls.length && (
            <button
              type="button"
              className="mt-3 text-mut hover:underline"
              onClick={() => setAllPulls(true)}
            >
              {pulls.length - shownPulls.length} more
            </button>
          )}
        </section>
      )}
      {wanted && lasting.length + pulls.length === 0 && (
        <p className="text-mut">Nothing matches "{wanted}".</p>
      )}
    </>
  );
}
