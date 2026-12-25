import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { outgoingQuery } from "../data/outgoing";
import { servicePath, useReleaseHistory } from "../data/queries";
import {
  OutgoingHostPage,
  OutgoingHosts,
  OutgoingUnseen,
} from "../features/monitor/OutgoingView";
import {
  outgoingFilter,
  pickedSpan,
  plans,
  rangeOf,
  rangeText,
} from "../features/monitor/range";
import { touched } from "../features/monitor/signals";
import { sendsTraces } from "../features/monitor/useOutgoing";

const minute = 60_000;

// Monitor's Outgoing view (ADR 2026-12-23-outgoing-requests): the sites a
// service calls over the range or the stretch picked on the charts, or
// with ?host= what it asked one of them and what that one answered.
// /shop/production/worker/monitor/outgoing?range=7d&host=api.example.com
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor/outgoing",
)({
  validateSearch: (s: Record<string, unknown>): { host?: string } => ({
    host: typeof s.host === "string" && s.host ? s.host : undefined,
  }),
  loaderDeps: ({ search: { range, from, to, host } }) => ({
    range,
    from,
    to,
    host,
  }),
  loader: async ({ context: { queryClient }, params, deps }) => {
    const ref = servicePath(params);
    // The tables', then the charts': these keep the whole range when a
    // stretch of it is picked.
    const charts = { range: rangeOf(deps), host: deps.host };
    await Promise.all(
      [deps, charts].map((d) =>
        queryClient.ensureQueryData(outgoingQuery(ref, outgoingFilter(d))),
      ),
    );
  },
  component: OutgoingRequests,
});

function OutgoingRequests() {
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const { data: outgoing, dataUpdatedAt } = useSuspenseQuery(
    outgoingQuery(ref, outgoingFilter(search)),
  );
  const releases = useReleaseHistory(ref);
  const range = rangeOf(search);
  const picked = pickedSpan(search);
  if (!outgoing.totals.requests) {
    if (!sendsTraces(outgoing)) return <OutgoingUnseen outgoing={outgoing} />;
    const whom = search.host ?? "other hosts";
    return (
      <p className="text-mut">
        {picked
          ? `No requests to ${whom} in this time.`
          : `No requests to ${whom} in the ${rangeText[range].toLowerCase()}.`}
      </p>
    );
  }
  const now = Math.floor(dataUpdatedAt / minute) * minute;
  if (!search.host)
    return (
      <OutgoingHosts
        outgoing={outgoing}
        releases={releases}
        until={picked?.[1] ?? now}
        params={ref}
      />
    );
  const span = picked ?? ([now - plans[range].ms, now] as const);
  return (
    <OutgoingHostPage
      serviceRef={ref}
      host={search.host}
      outgoing={outgoing}
      releases={releases}
      span={span}
      now={now}
      hours={picked || range === "3h" ? touched(span, 60 * minute) : undefined}
    />
  );
}
