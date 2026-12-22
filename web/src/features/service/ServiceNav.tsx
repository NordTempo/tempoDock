import { useQuery } from "@tanstack/react-query";
import { Link, useLinkProps } from "@tanstack/react-router";
import { type ReactNode, Suspense } from "react";
import {
  findService,
  queries,
  serviceRef as refOf,
  servicePath,
  useEnvironment,
  useSession,
  useWhyNot,
  whyNot,
} from "../../data/queries";
import type { ServiceRef, ServiceView } from "../../data/types";
import { useOrg } from "../../shell/location";
import { Icon } from "../../ui/icons";
import { Menu, menuItem } from "../../ui/kit";
import { serviceState, toneText } from "../../ui/status";
import { useErrorCount } from "../errors/data";
import { EnvSwitch } from "./EnvSwitch";
import { useTabMarks } from "./tabMarks";
import { menuFor, type ServicePlace, samePlace, serviceTabs } from "./tabs";
import { useServicePlace } from "./useServicePlace";

/**
 * A service's part of the side menu: the way back to every project, its
 * project, a switch to the environment's other services, its environments
 * and its pages. While it loads, the rows the address alone can give.
 */
export default function ServiceNav({
  serviceRef: ref,
}: {
  serviceRef: ServiceRef;
}) {
  const org = useOrg();
  const { data } = useQuery(queries.overview(ref.project));
  const view = data && findService(data, ref);
  const loading = (
    <>
      <Names serviceRef={ref} />
      <Rows
        serviceRef={ref}
        groups={[serviceTabs.filter((t) => t.label === "Overview")]}
      />
    </>
  );
  return (
    <>
      <Link
        to="/$org"
        params={{ org }}
        activeOptions={{ exact: true }}
        className="nav-row mb-3"
      >
        <span aria-hidden className="w-[14px] text-center text-mut">
          ←
        </span>
        Projects
      </Link>
      {view ? (
        <Suspense fallback={loading}>
          <Loaded serviceRef={ref} view={view} />
        </Suspense>
      ) : (
        loading
      )}
    </>
  );
}

function Loaded({
  serviceRef: ref,
  view,
}: {
  serviceRef: ServiceRef;
  view: ServiceView;
}) {
  const { staged, domain, uptime } = useTabMarks(ref, view);
  const canShell = useWhyNot("admin", ref) === undefined;
  const errors = useErrorCount(ref, view.domains.length > 0);
  return (
    <>
      <Names serviceRef={ref} switcher />
      <div className="mt-1.5 mb-3 px-2">
        <EnvSwitch {...ref} />
      </div>
      <Rows
        serviceRef={ref}
        groups={menuFor(view, canShell)}
        after={({ label }) => (
          <>
            {staged[label] && (
              <span
                className="text-warn"
                role="img"
                aria-label=", changes waiting to apply"
                title="Changes waiting to apply"
              >
                <span className="dot" />
              </span>
            )}
            {label === "Errors" && !!errors && (
              <span className="text-2xs text-fail">
                <span className="sr-only">, </span>
                {errors}
                <span className="sr-only"> open</span>
              </span>
            )}
            {label === "Resources" && uptime && <Warning {...uptime} />}
          </>
        )}
        domains={
          <DomainsRow serviceRef={ref}>
            {domain && <Warning {...domain} />}
          </DomainsRow>
        }
      />
    </>
  );
}

/** The way to Settings' Domains section, where Settings is the page marked. */
function DomainsRow({
  serviceRef: ref,
  children,
}: {
  serviceRef: ServiceRef;
  children: ReactNode;
}) {
  const org = useOrg();
  const { "aria-current": _, ...link } = useLinkProps({
    to: "/$org/$project/$environment/$service/settings",
    params: { org, ...ref },
    hash: "domains",
  });
  return (
    <a {...link} className="nav-row">
      <Icon name="globe" className="text-mut" />
      <span className="flex-1">Domains</span>
      {children}
    </a>
  );
}

const Warning = ({ says }: { says: string }) => (
  <span
    className="text-2xs text-warn"
    role="img"
    aria-label={`, ${says}`}
    title={says}
  >
    ▲
  </span>
);

/** The project, which opens it, and the service, which opens the switch. */
function Names({
  serviceRef: ref,
  switcher,
}: {
  serviceRef: ServiceRef;
  switcher?: boolean;
}) {
  const org = useOrg();
  return (
    <div className="flex min-h-[28px] items-center gap-1.5 px-2 font-semibold">
      <Link
        to="/$org/$project/$environment"
        params={{ org, project: ref.project, environment: ref.environment }}
        activeOptions={{ exact: true }}
        title={`Open ${ref.project}`}
        className="inline-block max-w-[45%] shrink-0 truncate hover:underline"
      >
        {ref.project}
      </Link>
      <span aria-hidden className="text-mut">
        /
      </span>
      {switcher ? (
        <ServiceSwitch serviceRef={ref} />
      ) : (
        <span className="truncate">{ref.service}</span>
      )}
    </div>
  );
}

/** The environment's services; picking one keeps the page you're on. */
function ServiceSwitch({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const place = useServicePlace();
  const canShell = whyNot(useSession(), "admin", ref) === undefined;
  const { services } = useEnvironment(ref);
  return (
    <Menu
      label={`Service: ${ref.service}`}
      className="min-w-0 flex-1"
      button={
        <span className="flex min-w-0 flex-1 items-center gap-1.5">
          <span className="min-w-0 flex-1 truncate text-left">
            {ref.service}
          </span>
          <Icon name="chevronDown" size={12} className="text-mut" />
        </span>
      }
    >
      {(close) =>
        services.map((s) => {
          const { tone, label } = serviceState(s);
          const fine = tone !== "fail" && tone !== "warn" && tone !== "prog";
          return (
            <Link
              key={s.service.id}
              to={samePlace(place, s, canShell).to}
              params={{ org, ...refOf(s.service) }}
              role="menuitem"
              aria-current={s.service.name === ref.service ? "page" : undefined}
              onClick={close}
              className={menuItem}
            >
              <span className="min-w-0 flex-1 truncate">{s.service.name}</span>
              {!fine && (
                <span className={`text-2xs ${toneText[tone]}`}>{label}</span>
              )}
            </Link>
          );
        })
      }
    </Menu>
  );
}

/** The pages, a gap between groups; `domains` ends the working group. */
function Rows({
  serviceRef: ref,
  groups,
  after,
  domains,
}: {
  serviceRef: ServiceRef;
  groups: readonly (readonly ServicePlace[])[];
  after?: (place: ServicePlace) => ReactNode;
  domains?: ReactNode;
}) {
  const org = useOrg();
  return groups.map((places, i) => (
    <div key={places[0]?.label} className="mb-3 flex flex-col gap-0.5">
      {places.map((place) => (
        <Link
          key={place.to}
          to={place.to}
          params={{ org, ...servicePath(ref) }}
          activeOptions={{
            exact: place.label === "Overview" || place.label === "Logs",
            includeSearch: false,
          }}
          title={`${place.label} (${place.key.toUpperCase()})`}
          className="nav-row"
        >
          <Icon name={place.icon} className="text-mut" />
          <span className="flex-1">{place.label}</span>
          {after?.(place)}
        </Link>
      ))}
      {i === 1 && domains}
    </div>
  ));
}
