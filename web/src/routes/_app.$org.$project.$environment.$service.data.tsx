import { createFileRoute } from "@tanstack/react-router";
import { lazy, Suspense, useMemo, useState } from "react";
import { useIsSharedDatabase, useService } from "../data/queries";
import { ImportDrop } from "../features/backups/ImportDrop";
import type { Engine } from "../features/backups/importDump";
import { ConnectHint } from "../features/connect/ConnectHint";
import { DataSourceContext } from "../features/data/api";
import { DataPanel } from "../features/data/DataPanel";
import {
  searchView,
  validateDataSearch,
  viewSearch,
} from "../features/data/search";
import { serviceSource } from "../features/data/source";

const ImportDialog = lazy(() => import("../features/backups/ImportDialog"));

// The Data tab of a database service (ADR 0016). Its component, the grid
// and the panel are one lazy chunk; CodeMirror is another, loaded by the
// SQL tab. Everything the panel shows is in the URL:
// /shop/staging/postgres/data?table=public.orders&order=-total&filter=[...]
// Under the panel, how to reach it with `dock connect`; an empty
// template database takes a dropped dump, except ClickHouse, which loads
// backups, not dumps.

export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/data",
)({
  validateSearch: validateDataSearch,
  component: DataTab,
});

function DataTab() {
  const { org, project, environment, service } = Route.useParams();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  const ref = useMemo(
    () => ({ project, environment, service }),
    [project, environment, service],
  );
  const source = useMemo(() => serviceSource(ref), [ref]);
  // A dropped file belongs to the service it was dropped on: moving to
  // another one forgets it.
  const target = `${org}/${project}/${environment}/${service}`;
  const [dropped, setDropped] = useState<{
    file: File;
    engine: Engine;
    target: string;
  }>();
  if (dropped && dropped.target !== target) setDropped(undefined);
  const template = !!useService(ref).service.template;
  const shared = useIsSharedDatabase(project);
  return (
    <div className="dock-g flex flex-col gap-3">
      <DataSourceContext value={source}>
        <DataPanel
          view={searchView(search)}
          onView={(next) => navigate({ search: viewSearch(next) })}
          className="h-[calc(100vh-var(--shell-top)-var(--service-top)-100px)] min-h-[480px] max-sm:h-[720px]"
          empty={
            template && !shared
              ? (engine) =>
                  engine !== "clickhouse" && (
                    <ImportDrop
                      serviceRef={ref}
                      engine={engine}
                      onFile={(file) => setDropped({ file, engine, target })}
                    />
                  )
              : undefined
          }
        />
      </DataSourceContext>
      <details className="group">
        <summary className="btn sm w-fit cursor-pointer list-none">
          Connect from your machine
          <span aria-hidden className="text-faint group-open:rotate-90">
            ›
          </span>
        </summary>
        <div className="pt-3">
          <ConnectHint serviceRef={ref} />
        </div>
      </details>
      {dropped && (
        <Suspense fallback={null}>
          <ImportDialog
            key={target}
            serviceRef={ref}
            org={org}
            engine={dropped.engine}
            file={dropped.file}
            onClose={() => setDropped(undefined)}
          />
        </Suspense>
      )}
    </div>
  );
}
