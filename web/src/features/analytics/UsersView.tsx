import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Fragment, type ReactNode } from "react";
import { useOrg } from "../../shell/location";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { ago } from "../../ui/format";
import { Panel } from "../../ui/kit";
import {
  type Filter,
  type SiteUser,
  type StatsRange,
  siteUserQuery,
  siteUsersQuery,
} from "./data";
import { count, country } from "./parts";
import { custom } from "./ranges";

// A site's users (ADR 0122): the people seen in the range, the most

const day = 86_400_000;

export function UsersView({
  project,
  site,
  range,
  filters,
  user,
  onUser,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
  /** The person whose profile shows; the first if none. */
  user?: string;
  onUser: (id: string) => void;
}) {
  const { data, error, refetch } = useQuery(
    siteUsersQuery(project, site, range, filters),
  );
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  if (!data) return <p className="text-mut">Loading…</p>;
  if (!data.store_online)
    return <p className="text-warn-text">{data.store_error}</p>;
  const users = data.users ?? [];
  const picked = users.find((u) => u.id === user) ?? users[0];
  return (
    <div className="@container/tab flex flex-col gap-3">
      {data.daily && (
        <NeedsRemember project={project} site={site}>
          Visitors are a new hash every day, so this shows today only.
        </NeedsRemember>
      )}
      {data.notice && <p className="text-xs text-mut">{data.notice}</p>}
      <div className="grid gap-4 @min-[640px]/tab:grid-cols-[minmax(0,1.6fr)_minmax(0,1fr)]">
        <Panel className="@container">
          <table className="tabular-nums">
            <thead>
              <tr>
                <th>Visitor</th>
                <th className="@max-[520px]:hidden">Where</th>
                <th className="w-20 text-right">Sessions</th>
                <th className="w-20 text-right @max-[520px]:hidden">Views</th>
                <th className="w-24 text-right">Last seen</th>
              </tr>
            </thead>
            <tbody>
              {users.map((u) => (
                <Fragment key={u.id}>
                  <tr
                    aria-selected={u.id === picked?.id}
                    className={
                      u.id === picked?.id ? "bg-info/8" : "hover:bg-hover"
                    }
                  >
                    <td className="max-w-0 truncate font-mono">
                      <button
                        type="button"
                        onClick={() => onUser(u.id)}
                        className="w-full truncate text-left"
                        title={u.id}
                      >
                        {nameOf(u.id)}
                      </button>
                    </td>
                    <td className="max-w-0 truncate @max-[520px]:hidden">
                      {where(u)}
                    </td>
                    <td className="text-right">{count(u.sessions)}</td>
                    <td className="text-right @max-[520px]:hidden">
                      {count(u.pageviews)}
                    </td>
                    <td className="text-right text-mut">
                      {agoMs(u.last_seen)}
                    </td>
                  </tr>
                  {u.id === user && (
                    <tr className="@min-[640px]/tab:hidden">
                      <td colSpan={5} className="whitespace-normal">
                        <Profile
                          project={project}
                          site={site}
                          u={u}
                          to={data.to}
                          daily={data.daily}
                        />
                      </td>
                    </tr>
                  )}
                </Fragment>
              ))}
              {users.length === 0 && (
                <tr>
                  <td colSpan={5} className="text-mut">
                    Nobody in this range.
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </Panel>
        {picked && (
          <div className="@max-[640px]/tab:hidden">
            <Profile
              project={project}
              site={site}
              u={picked}
              to={data.to}
              daily={data.daily}
            />
          </div>
        )}
      </div>
    </div>
  );
}

/** Says what is missing without Remember visitors, and where to turn it on. */
export function NeedsRemember({
  project,
  site,
  children,
}: {
  project: string;
  site: string;
  children: ReactNode;
}) {
  const org = useOrg();
  return (
    <p className="text-warn-text">
      {children} Turn on{" "}
      <Link
        to="/$org/analytics/$project/$site/settings"
        params={{ org, project, site }}
        className="underline"
      >
        Remember visitors
      </Link>{" "}
      to follow them across the year.
    </p>
  );
}

function Profile({
  project,
  site,
  u,
  to,
  daily,
}: {
  project: string;
  site: string;
  u: SiteUser;
  to: number;
  daily: boolean;
}) {
  const end = Math.floor((to - 1) / day) * day + day;
  const { data, error } = useQuery({
    ...siteUserQuery(project, site, u.id, custom(end - 35 * day, end)),
    enabled: !daily,
  });
  const active = new Set(data?.days ?? []);
  const facts: [string, string][] = [
    [
      "First seen",
      `${agoMs(u.first_seen)}${u.channel ? ` from ${u.channel}` : ""}`,
    ],
    ["Sessions, views", `${count(u.sessions)}, ${count(u.pageviews)}`],
    ["Where", where(u) || "-"],
    ["Device", [u.device, u.browser, u.os].filter(Boolean).join(", ") || "-"],
  ];
  return (
    <Panel className="flex flex-col gap-2 p-3">
      <h2 className="font-mono font-semibold">{nameOf(u.id)}</h2>
      <div className="text-sm">
        {facts.map(([k, v]) => (
          <div
            key={k}
            className="flex justify-between gap-2.5 border-b border-soft py-1"
          >
            <span className="text-mut">{k}</span>
            <span className="truncate text-right">{v}</span>
          </div>
        ))}
      </div>
      {!daily && (
        <>
          <span className="mt-2 text-xs text-mut">Days seen, last 5 weeks</span>
          {error ? (
            <p className="text-warn-text">Couldn't read their days.</p>
          ) : !data ? (
            <p className="text-mut">Loading…</p>
          ) : !data.store_online ? (
            <p className="text-warn-text">{data.store_error}</p>
          ) : (
            <div className="grid max-w-56 grid-cols-7 gap-0.5">
              {Array.from({ length: 35 }, (_, i) => {
                const d = end - (35 - i) * day;
                return (
                  <i
                    key={d}
                    title={new Date(d).toISOString().slice(0, 10)}
                    className={`block h-3 rounded-xs ${active.has(d) ? "bg-info" : "bg-soft"}`}
                  />
                );
              })}
            </div>
          )}
        </>
      )}
    </Panel>
  );
}

const where = (u: SiteUser) =>
  [u.city, u.country && country(u.country)].filter(Boolean).join(", ");

const agoMs = (ms: number) => ago(new Date(ms).toISOString());

const adjectives = [
  "amber",
  "quiet",
  "brisk",
  "calm",
  "north",
  "still",
  "bright",
  "lunar",
  "steady",
  "swift",
  "gentle",
  "polar",
  "dusky",
  "early",
  "frosty",
  "golden",
  "hazy",
  "keen",
  "mellow",
  "misty",
  "noble",
  "pale",
  "rapid",
  "rustic",
  "silver",
  "sunny",
  "tidal",
  "velvet",
  "wild",
  "windy",
  "young",
  "zesty",
];
const nouns = [
  "otter",
  "fjord",
  "heron",
  "birch",
  "lynx",
  "harbor",
  "comet",
  "moss",
  "raven",
  "tide",
  "pine",
  "elk",
  "badger",
  "cove",
  "dune",
  "falcon",
  "glacier",
  "hare",
  "island",
  "juniper",
  "kestrel",
  "lark",
  "maple",
  "orca",
  "pebble",
  "quail",
  "reef",
  "sparrow",
  "thistle",
  "valley",
  "willow",
  "wren",
];

/**
 * A person's name made from their hash: "amber-otter-3f". The words come
 * from all of it, mixed (FNV-1a), so IDs that differ only at the end
 * still read apart.
 */
export function nameOf(id: string) {
  let h = 0x811c9dc5;
  for (let i = 0; i < id.length; i++)
    h = Math.imul(h ^ id.charCodeAt(i), 0x01000193) >>> 0;
  return `${adjectives[h % adjectives.length]}-${nouns[(h >>> 16) % nouns.length]}-${id.slice(-2)}`;
}
