import { Link, useNavigate } from "@tanstack/react-router";
import type { ReactNode } from "react";
import {
  serviceRef as refOf,
  useEnvironment,
  useProjectOverview,
  useService,
  useSession,
  useWhyNot,
  whyNot,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { Icon } from "../../ui/icons";
import { Menu, menuItem, StateText } from "../../ui/kit";
import { Crumb, PathBar, Slash } from "../../ui/PathBar";
import { serviceState, type Tone, toneText } from "../../ui/status";
import { useErrorCount } from "../errors/data";
import { viewsFor } from "../monitor/views";
import { EnvironmentSwitch, ProjectSwitch } from "../overview/PathCrumbs";
import { Actions } from "./ServiceHeader";
import { useTabMarks } from "./tabMarks";
import { type ServicePlace, samePlace, serviceBar, tabsFor } from "./tabs";
import { useServicePlace } from "./useServicePlace";

/**
 * A service's bar: project / service / environment, each a switch, its
 * pages (the ones used less under More) and its actions. G then a letter
 * opens a page, S its Settings.
 */
export function ServiceBar({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const view = useService(ref);
  const navigate = useNavigate();
  const canShell = useWhyNot("admin", ref) === undefined;
  const open = ({ to }: ServicePlace) =>
    navigate({ to, params: { org, ...ref } });
  useShortcuts([
    ...[...tabsFor(view, canShell), ...viewsFor(view)].map((place) => ({
      key: place.key,
      label: place.label.toLowerCase(),
      run: () => open(place),
    })),
    {
      key: "s",
      label: "settings",
      run: () =>
        navigate({
          to: "/$org/$project/$environment/$service/settings",
          params: { org, ...ref },
        }),
    },
  ]);
  const { staged, domain, uptime } = useTabMarks(ref, view);
  const errors = useErrorCount(ref, view.domains.length > 0);
  const { tabs, more } = serviceBar(view, canShell);
  return (
    <PathBar
      path={<ServicePath serviceRef={ref} />}
      label="Service"
      tabs={tabs.map((place) => (
        <PlaceLink key={place.to} place={place} serviceRef={ref}>
          {staged[place.label] && (
            <span
              className="ml-1.5 text-warn"
              role="img"
              aria-label=", changes waiting to apply"
              title="Changes waiting to apply"
            >
              <span className="dot" />
            </span>
          )}
          {place.label === "Settings" && domain && <Warning {...domain} />}
          {place.label === "Errors" && !!errors && (
            <span className="ml-1.5 text-xs text-fail">
              <span className="sr-only">, </span>
              {errors}
              <span className="sr-only"> open</span>
            </span>
          )}
        </PlaceLink>
      ))}
      more={<MorePages serviceRef={ref} places={more} uptime={uptime} />}
      actions={<Actions serviceRef={ref} />}
    />
  );
}

type Mark = { word: string; says: string };

const Warning = ({ word, says }: Mark) => (
  <span
    className="ml-1.5 text-xs text-warn"
    role="img"
    aria-label={`, ${says}`}
    title={says}
  >
    ▲ {word}
  </span>
);

/** A link to one of the service's pages, marked on it and on what is under it. */
function PlaceLink({
  serviceRef: ref,
  place,
  close,
  children,
}: {
  serviceRef: ServiceRef;
  place: ServicePlace;
  /** Closes the menu the link is a row of. */
  close?: () => void;
  children?: ReactNode;
}) {
  const org = useOrg();
  return (
    <Link
      to={place.to}
      params={{ org, ...ref }}
      activeOptions={{
        exact: place.label === "Overview" || place.label === "Logs",
        includeSearch: false,
      }}
      title={`${place.label} (${place.key.toUpperCase()})`}
      {...(close && {
        role: "menuitem",
        onClick: close,
        className: menuItem,
      })}
    >
      {place.label}
      {children}
    </Link>
  );
}

function MorePages({
  serviceRef: ref,
  places,
  uptime,
}: {
  serviceRef: ServiceRef;
  places: readonly ServicePlace[];
  uptime: Mark | undefined;
}) {
  const org = useOrg();
  const here = useServicePlace();
  const current = places.find((place) => place.to === here.to);
  return (
    <Menu
      label={[current?.label, "More pages", uptime?.says]
        .filter(Boolean)
        .join(", ")}
      className="flex flex-none"
      button={
        <span
          className={`flex h-full items-center gap-1.5 px-2.5 hover:text-fg ${current ? "text-fg shadow-[inset_0_-2px_0_var(--color-fg)]" : "text-mut"}`}
        >
          {current?.label ?? "More"}
          {uptime && <Warning {...uptime} />}
          <Icon name="chevronDown" size={12} />
        </span>
      }
    >
      {(close) => (
        <>
          {places.map((place) => (
            <PlaceLink
              key={place.to}
              place={place}
              serviceRef={ref}
              close={close}
            >
              {place.label === "Resources" && uptime && <Warning {...uptime} />}
            </PlaceLink>
          ))}
          <Link
            to="/$org/$project/$environment/$service/settings"
            params={{ org, ...ref }}
            hash="domains"
            activeOptions={{ includeHash: true, includeSearch: false }}
            role="menuitem"
            onClick={close}
            className={menuItem}
          >
            Domains
          </Link>
        </>
      )}
    </Menu>
  );
}

/** Project / service / environment. The name of the service is the page's heading. */
function ServicePath({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const place = useServicePlace();
  const session = useSession();
  const view = useService(ref);
  const { services } = useEnvironment(ref);
  const state = serviceState(view);
  const serving = view.service.active_release;
  const fine = state.tone === "ok";
  const canShell = (environment: string) =>
    whyNot(session, "admin", { project: ref.project, environment }) ===
    undefined;
  const twins = useProjectOverview(ref.project).environments.flatMap((e) => {
    const twin = e.services.find((s) => s.service.name === ref.service);
    return twin ? [{ environment: e.environment, view: twin }] : [];
  });
  const tones = new Map(
    twins.flatMap((t): [string, Tone][] => {
      const { tone } = serviceState(t.view);
      return tone === "fail" || tone === "warn"
        ? [[t.environment.name, tone]]
        : [];
    }),
  );
  const pr = twins.find((t) => t.environment.name === ref.environment)
    ?.environment.preview;
  return (
    <>
      <span className="flex min-w-0 items-center">
        <Link
          to="/$org/$project/$environment"
          params={{ org, project: ref.project, environment: ref.environment }}
          activeOptions={{ exact: true }}
          title={`Open ${ref.project}`}
          className="max-w-[20ch] truncate hover:underline"
        >
          {ref.project}
        </Link>
        <ProjectSwitch project={ref.project} />
      </span>
      <Slash />
      <span className="flex min-w-0 items-center">
        {fine && (
          <span
            role="img"
            aria-label={state.label}
            title={serving ? `${state.label}, r${serving}` : state.label}
            className="ml-1.5 text-ok"
          >
            <span className="dot" />
          </span>
        )}
        <h1 className="sr-only">{ref.service}</h1>
        <span className="flex min-w-0 font-semibold">
          {services.length < 2 ? (
            <span aria-hidden className="max-w-[26ch] truncate px-1.5">
              {ref.service}
            </span>
          ) : (
            <Crumb label={`Service: ${ref.service}`} text={ref.service}>
              {(close) =>
                services.map((s) => {
                  const { tone, label } = serviceState(s);
                  return (
                    <Link
                      key={s.service.id}
                      to={samePlace(place, s, canShell(ref.environment)).to}
                      params={{ org, ...refOf(s.service) }}
                      role="menuitem"
                      aria-current={
                        s.service.name === ref.service ? "page" : undefined
                      }
                      onClick={close}
                      className={menuItem}
                    >
                      <span className="min-w-0 flex-1 truncate">
                        {s.service.name}
                      </span>
                      {tone !== "ok" && (
                        <span className={`text-2xs ${toneText[tone]}`}>
                          {label}
                        </span>
                      )}
                    </Link>
                  );
                })
              }
            </Crumb>
          )}
        </span>
        {!fine && <StateText state={state} className="mr-1.5 text-xs" />}
        {view.service.staged === "archive" && (
          <span className="mr-1.5 text-xs text-warn">archive staged</span>
        )}
      </span>
      <Slash />
      <EnvironmentSwitch
        environments={twins.map((t) => t.environment)}
        picked={ref.environment}
        tones={tones}
        row={({ name }, { key, ...props }) => {
          const twin = twins.find((t) => t.environment.name === name);
          return (
            <Link
              key={key}
              to={twin ? samePlace(place, twin.view, canShell(name)).to : "."}
              params={{ org, ...ref, environment: name }}
              {...props}
            />
          );
        }}
      />
      {pr && (
        <a
          href={pr.url}
          target="_blank"
          rel="noreferrer"
          title={`${pr.repo}#${pr.number}: ${pr.title} by ${pr.author}`}
          className="font-mono text-info text-xs hover:underline"
        >
          PR #{pr.number}
        </a>
      )}
    </>
  );
}
