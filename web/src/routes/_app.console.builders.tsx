import { useQuery } from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import { Fragment, lazy, Suspense, useState } from "react";
import { queries } from "../data/queries";
import {
  type Builder,
  buildersQuery,
  kindsOf,
  onlyOf,
  useBuilders,
} from "../features/builders/data";
import { buildkitState, capsOf } from "../features/builders/parts";
import { ConsoleTabs } from "../features/console/ConsoleTabs";
import { type QueueBuilder, queueQuery } from "../features/queue/data";
import { useShortcuts } from "../shell/keys";
import { since } from "../ui/format";
import { Act, Glyph, Page, PageBar, Panel, StateText } from "../ui/kit";

const AddBuilder = lazy(() => import("../features/builders/AddBuilder"));

// The builders (ADR 0113, Saile's pick A): one row each with BuildKit's
// state, what it builds, parallel builds, caps and scans, and under it
// what builds and waits there now. That part is the console's deploy
// queue, which events keep live; BuildKit's state is read as the page
// opens (and after a change), since nothing says when BuildKit stops.
export const Route = createFileRoute("/_app/console/builders")({
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(queries.session()),
      queryClient.ensureQueryData(buildersQuery()),
    ]),
  component: Tabbed,
});

function Tabbed() {
  return (
    <ConsoleTabs>
      <Builders />
    </ConsoleTabs>
  );
}

function Builders() {
  const data = useBuilders();
  const builders = data.builders ?? [];
  const registry = data.registry;
  const queueRead = useQuery(queueQuery(true));
  const queue = queueRead.data;
  const [adding, setAdding] = useState(false);
  useShortcuts([
    { key: "n", label: "add builder", run: () => setAdding(true) },
  ]);

  const at = (name: string) => queue?.builders?.find((b) => b.name === name);
  const building = builders.reduce(
    (n, b) => n + (at(b.server)?.running?.length ?? 0),
    0,
  );
  const waiting = builders.reduce(
    (n, b) => n + (at(b.server)?.waiting?.length ?? 0),
    0,
  );

  return (
    <>
      <PageBar
        title="Builders"
        after={
          <span className="text-mut">
            {builders.length} {builders.length === 1 ? "builder" : "builders"}
            {queue
              ? ` · ${building} building · ${waiting} waiting`
              : queueRead.isError
                ? " · the queue couldn't be read"
                : ""}
          </span>
        }
        actions={
          <Act
            primary
            cli="dock builder add <server>"
            onClick={() => setAdding(true)}
          >
            Add builder <kbd>N</kbd>
          </Act>
        }
      />
      <Page>
        {!registry && (
          <p className="text-warn-text">
            <span className="text-warn">
              <Glyph char="▲" />
            </span>{" "}
            Builds run where the app runs, because there's no registry.
          </p>
        )}
        <Panel className="@container">
          <table>
            <thead>
              <tr>
                <th>Builder</th>
                <th>BuildKit</th>
                <th className="@max-[520px]:hidden">Builds</th>
                <th className="@max-[600px]:hidden">Parallel</th>
                <th className="@max-[820px]:hidden">Caps</th>
                <th className="@max-[820px]:hidden">Scans</th>
                <th className="@max-[520px]:hidden">Now</th>
                <th aria-hidden />
              </tr>
            </thead>
            <tbody>
              {builders.map((b) => (
                <Row
                  key={b.server}
                  builder={b}
                  queue={at(b.server)}
                  known={!!queue}
                />
              ))}
              {builders.length === 0 && (
                <tr>
                  <td colSpan={8} className="text-mut">
                    No server builds images: source deploys fail until one does.
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </Panel>
        <p className="text-mut">
          BuildKit stops 5 minutes after its last build and starts with the next
          one.
        </p>
      </Page>
      {adding && (
        <Suspense fallback={null}>
          <AddBuilder onClose={() => setAdding(false)} />
        </Suspense>
      )}
    </>
  );
}

function Row({
  builder: b,
  queue,
  known,
}: {
  builder: Builder;
  queue?: QueueBuilder;
  known: boolean;
}) {
  const running = queue?.running ?? [];
  const waiting = queue?.waiting ?? [];
  const only = onlyOf(b);
  const scans = [
    b.scans_production && "production",
    b.scans_non_production && "non-production",
  ].filter(Boolean);
  return (
    <Fragment>
      <tr className="row-link">
        <td className="py-2.5 @max-[520px]:w-full @max-[520px]:whitespace-normal">
          <Link
            to="/console/builders/$server"
            params={{ server: b.server }}
            className="row-main font-mono font-medium"
          >
            {b.server}
          </Link>
          {b.local && (
            <div className="text-xs text-mut">control plane, builds last</div>
          )}
          <div className="text-xs text-mut @min-[520px]:hidden">
            {kindsOf(b)}, {running.length} of {b.parallel} building
          </div>
        </td>
        <td className="py-2.5">
          <StateText state={buildkitState(b, running.length)} />
        </td>
        <td className="py-2.5 @max-[520px]:hidden">
          {kindsOf(b)}
          {only && <span className="text-mut"> · {only}</span>}
        </td>
        <td className="py-2.5 @max-[600px]:hidden">
          {running.length} of {b.parallel}
        </td>
        <td className="py-2.5 text-mut @max-[820px]:hidden">
          {capsOf(b)}
          {b.pending && <div className="text-xs">newer caps when idle</div>}
        </td>
        <td className="py-2.5 @max-[820px]:hidden">
          {scans.length === 2 ? "all" : scans.join("") || "none"}
        </td>
        <td className="py-2.5 @max-[520px]:hidden">
          {running.length || waiting.length ? (
            <>
              {running.length > 0 && `${running.length} building`}
              {running.length > 0 && waiting.length > 0 && ", "}
              {waiting.length > 0 && (
                <span className="text-warn-text">{waiting.length} waiting</span>
              )}
            </>
          ) : (
            <span className="text-mut">{known ? "nothing" : "·"}</span>
          )}
        </td>
        <td className="row-go" aria-hidden>
          ›
        </td>
      </tr>
      {(running.length > 0 || waiting.length > 0) && (
        <tr className="bg-panel">
          <td colSpan={8} className="py-1.5 text-sm whitespace-normal">
            <span className="flex flex-wrap gap-x-5 gap-y-1">
              {running.map((it) => (
                <span key={`r-${it.id ?? it.since}`}>
                  <span className="text-ok">
                    <Glyph char="●" />
                  </span>{" "}
                  <span className="font-mono">
                    {it.org}/{it.project}/{it.service}
                  </span>{" "}
                  {it.environment} r{it.release}{" "}
                  <span className="text-mut">· {since(it.since)}</span>
                </span>
              ))}
              {waiting.map((it) => (
                <span key={`w-${it.id ?? it.since}`}>
                  <span className="text-warn">
                    <Glyph char="○" />
                  </span>{" "}
                  <span className="font-mono">
                    {it.org}/{it.project}/{it.service}
                  </span>{" "}
                  {it.environment} r{it.release}{" "}
                  <span className="text-warn-text">
                    waiting {since(it.queued_at)}
                  </span>
                </span>
              ))}
            </span>
          </td>
        </tr>
      )}
    </Fragment>
  );
}
