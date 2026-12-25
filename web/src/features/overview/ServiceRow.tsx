import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { queries, serviceRef } from "../../data/queries";
import type {
  ConnectedDatabase,
  ServiceLink,
  ServiceRef,
} from "../../data/types";
import { useOrg } from "../../shell/location";
import { ago } from "../../ui/format";
import { Icon, type IconName } from "../../ui/icons";
import { serviceState } from "../../ui/status";
import { Spark } from "../analytics/parts";
import { DatabaseLink } from "../databases/DatabaseLink";
import {
  deployedAt,
  factOf,
  requestsPerSlot,
  type ServiceKind,
  type ServiceLine,
} from "./environmentList";
import { Mark } from "./Mark";
import { capital } from "./needs";

/** The icon that says what a service is for. */
export const kindIcon: Record<ServiceKind, IconName> = {
  site: "globe",
  worker: "gear",
  data: "database",
};

const rowLook = (roomy: boolean) =>
  `relative grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 border-t border-soft py-[9px] hover:bg-panel md:gap-x-[24px] md:py-0 ${
    roomy
      ? "md:min-h-[52px] md:grid-cols-[minmax(200px,1fr)_minmax(0,1fr)_minmax(0,1.2fr)_70px]"
      : "md:min-h-[38px] md:grid-cols-[minmax(200px,1fr)_minmax(0,1.1fr)_70px]"
  }`;

const nameLook =
  "block max-w-full min-w-0 truncate font-semibold no-underline after:absolute after:inset-0 after:outline-info after:content-[''] hover:underline focus-visible:outline-none focus-visible:after:outline-2 focus-visible:after:-outline-offset-2";

/**
 * A service in an open environment, the whole row a link to it: its mark,
 * the services it uses, factOf (an address opens the site), and when it
 * deployed. Pointing at it says its state, the variables it uses the
 * others by, and who deployed it. `roomy` rows, for a
 * project of a few services, also draw a site's last 24 hours. `watch`
 * marks the one W opens.
 */
export function ServiceRow({
  service: line,
  links,
  fact: moving,
  roomy,
  watch,
}: {
  service: ServiceLine;
  links: readonly ServiceLink[];
  /** What to say in place of factOf, like how far it is in a move. */
  fact?: string;
  roomy: boolean;
  watch: boolean;
}) {
  const org = useOrg();
  const { view, kind, needs } = line;
  const ref = serviceRef(view.service);
  const uses = links.filter((l) => l.from === ref.service);
  const at = deployedAt(view);
  const fact = moving || factOf(line);
  const live = view.domains.some(
    (d) => d.hostname === fact && d.status === "active",
  );
  const state = serviceState(view);
  const by = (view.deploying ?? view.latest_release)?.created_by;
  const about = [
    capital(state.label),
    ...uses.map((l) => `Uses ${l.to}: ${(l.variables ?? []).join(", ")}`),
    at && `Deployed ${new Date(at).toLocaleString()}${by ? ` by ${by}` : ""}`,
  ]
    .filter(Boolean)
    .join("\n");
  return (
    <li className={rowLook(roomy)}>
      <span className="flex min-w-0 items-center gap-[8px]">
        <Mark of={ref.service} state={state} needs={needs} />
        <Icon name={kindIcon[kind]} size={15} />
        <Link
          to="/$org/$project/$environment/$service"
          params={{ org, ...ref }}
          title={about}
          className={nameLook}
        >
          {ref.service}
        </Link>
        {uses.length > 0 && (
          <>
            <span aria-hidden className="h-px w-[18px] flex-none bg-field" />
            <span className="min-w-0 flex-[1_1000_0] truncate text-ctl text-mut">
              <span className="sr-only">uses </span>
              {uses.map((l) => l.to).join(", ")}
            </span>
          </>
        )}
      </span>
      <span className="truncate text-mut max-md:order-1 max-md:col-span-2 max-md:pl-[20px] max-md:text-xs">
        {live ? (
          <a
            href={`https://${fact}`}
            target="_blank"
            rel="noreferrer"
            className="relative z-10 text-mut hover:text-fg hover:underline"
          >
            {fact}
          </a>
        ) : (
          fact
        )}
        {watch && !moving && (
          <>
            {" "}
            <kbd title="Watch the deploy">W</kbd>
          </>
        )}
      </span>
      {roomy && (
        <span className="max-md:order-2 max-md:col-span-2 max-md:pl-[20px] max-md:empty:hidden">
          {kind === "site" && <Requests service={ref} />}
        </span>
      )}
      <span className="text-right whitespace-nowrap text-mut tabular-nums">
        {at && ago(at)}
      </span>
    </li>
  );
}

/**
 * A shared database an open environment is connected to, a row like a
 * service's: the whole row opens the database's page, for who may see it.
 */
export function DatabaseRow({
  database: d,
  roomy,
}: {
  database: ConnectedDatabase;
  roomy: boolean;
}) {
  return (
    <li className={rowLook(roomy)}>
      <span className="flex min-w-0 items-center gap-[8px] pl-[14px]">
        <Icon name={kindIcon.data} size={15} />
        <DatabaseLink
          database={d}
          title={`Connected ${new Date(d.created_at).toLocaleString()}`}
          className={nameLook}
        >
          {d.name}
        </DatabaseLink>
      </span>
      <span className="truncate text-mut max-md:order-1 max-md:col-span-2 max-md:pl-[20px] max-md:text-xs">
        {d.access === "owner"
          ? "shared database"
          : `shared database, ${d.access === "read" ? "reads" : "changes rows in"} ${d.data}`}
      </span>
      {roomy && <span className="max-md:hidden" />}
      <span className="text-right whitespace-nowrap text-mut tabular-nums">
        {ago(d.created_at)}
      </span>
    </li>
  );
}

/** A service's requests in the last 24 hours; nothing when it had none. */
function Requests({ service }: { service: ServiceRef }) {
  const { data } = useQuery(queries.serviceTraffic(service, "24h"));
  const values = data && requestsPerSlot(data.points);
  return values && <Spark values={values} className="block h-[28px] w-full" />;
}
