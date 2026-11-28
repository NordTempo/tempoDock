import { useQuery } from "@tanstack/react-query";
import { createFileRoute, Link, notFound } from "@tanstack/react-router";
import { queries } from "../data/queries";
import { buildersQuery, kindsOf, useBuilders } from "../features/builders/data";
import { buildkitState, capsOf } from "../features/builders/parts";
import { BuilderSettings } from "../features/builders/Settings";
import { type QueueItem, queueQuery } from "../features/queue/data";
import { since } from "../ui/format";
import { Glyph, Page, PageBar, StateText } from "../ui/kit";

// One builder (mock A3): its state and what builds and waits there, then
// its settings. ?tab picks Builds or Settings.
export const Route = createFileRoute("/_app/console/builders_/$server")({
  validateSearch: (search: Record<string, unknown>): { tab?: "settings" } => ({
    tab: search.tab === "settings" ? "settings" : undefined,
  }),
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(queries.session()),
      queryClient.ensureQueryData(buildersQuery()),
    ]),
  component: BuilderPage,
});

function BuilderPage() {
  const { server } = Route.useParams();
  const { tab } = Route.useSearch();
  const b = (useBuilders().builders ?? []).find((x) => x.server === server);
  const queueRead = useQuery(queueQuery(true));
  const queue = queueRead.data?.builders?.find((x) => x.name === server);
  if (!b) throw notFound();
  const running = queue?.running ?? [];
  const waiting = queue?.waiting ?? [];
  const tabClass = (on: boolean) =>
    `-mb-px border-b-2 py-1.5 ${on ? "border-fg text-fg" : "border-transparent text-mut hover:text-fg"}`;
  return (
    <>
      <PageBar
        parent={<Link to="/console/builders">Builders</Link>}
        title={<span className="font-mono">{b.server}</span>}
        after={
          <>
            <StateText state={buildkitState(b, running.length)} />
            <span className="text-mut">
              {running.length} of {b.parallel} building · {kindsOf(b)} ·{" "}
              {capsOf(b)}
            </span>
          </>
        }
        actions={
          <Link
            className="btn"
            to="/console/servers/$server"
            params={{ server: b.server }}
          >
            Server
          </Link>
        }
      />
      <Page>
        <nav aria-label="Builder" className="flex gap-5 border-b border-line">
          <Link
            to="."
            search={{ tab: undefined }}
            className={tabClass(tab !== "settings")}
          >
            Builds
          </Link>
          <Link
            to="."
            search={{ tab: "settings" }}
            className={tabClass(tab === "settings")}
          >
            Settings
          </Link>
        </nav>
        {tab === "settings" ? (
          <BuilderSettings builder={b} />
        ) : (
          <section aria-label="Builds" className="flex max-w-[860px] flex-col">
            {running.length === 0 && waiting.length === 0 && (
              <p className="text-mut">
                {queueRead.data
                  ? "Nothing builds or waits here now."
                  : queueRead.isError
                    ? "The queue couldn't be read; open the page again."
                    : "Reading the queue."}
              </p>
            )}
            {running.map((it) => (
              <Item
                key={`r-${it.id ?? it.since}`}
                item={it}
                mark={
                  <span className="text-ok">
                    <Glyph char="●" />
                  </span>
                }
                when={`building ${since(it.since)}`}
              />
            ))}
            {waiting.map((it, i) => (
              <Item
                key={`w-${it.id ?? it.since}`}
                item={it}
                mark={<span className="font-mono text-mut">{i + 1}</span>}
                when={
                  <span className="text-warn-text">
                    waiting {since(it.queued_at)}
                  </span>
                }
              />
            ))}
            {running.length < b.parallel &&
              (running.length > 0 || waiting.length > 0) && (
                <p className="py-2 text-mut">
                  {b.parallel - running.length} of {b.parallel} slots free
                </p>
              )}
          </section>
        )}
      </Page>
    </>
  );
}

function Item({
  item: it,
  mark,
  when,
}: {
  item: QueueItem;
  mark: React.ReactNode;
  when: React.ReactNode;
}) {
  return (
    <div className="grid grid-cols-[24px_minmax(0,1fr)_auto] items-baseline gap-3 border-b border-line py-2">
      {mark}
      <span>
        <span className="font-mono">
          {it.org}/{it.project}/{it.service}
        </span>{" "}
        {it.environment} r{it.release}
        {it.commit?.sha && (
          <span className="font-mono text-mut">
            {" "}
            · {it.commit.sha.slice(0, 7)}
          </span>
        )}
      </span>
      <span className="text-mut">{when}</span>
    </div>
  );
}
