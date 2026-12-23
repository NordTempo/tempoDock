import { Link, useNavigate } from "@tanstack/react-router";
import {
  serviceRef as refOf,
  useEnvironment,
  useIsSharedDatabase,
  useProjectOverview,
  useService,
  useWhyNot,
} from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { menuItem, StateText } from "../../ui/kit";
import { Crumb, PathBar, Slash } from "../../ui/PathBar";
import { serviceState, type Tone, toneText } from "../../ui/status";
import { useErrorCount } from "../errors/data";
import { viewsFor } from "../monitor/views";
import { EnvironmentSwitch, ProjectSwitch } from "../overview/PathCrumbs";
import { ErrorCount, Warning } from "./Marks";
import { Actions } from "./ServiceHeader";
import { useTabMarks } from "./tabMarks";
import { samePlace, shellPlace, tabsFor } from "./tabs";
import { useServicePlace } from "./useServicePlace";

/**
 * A service's bar: project / service / environment, each a switch, its
 * tabs and its actions. G then a letter opens a tab, a view of Monitor or
 * the shell, S its Settings.
 */
export function ServiceBar({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const view = useService(ref);
  const navigate = useNavigate();
  const canShell = useWhyNot("admin", ref) === undefined;
  const tabs = tabsFor(view);
  useShortcuts([
    ...[...tabs, ...viewsFor(view), ...(canShell ? [shellPlace] : [])].map(
      ({ key, label, to }) => ({
        key,
        label: label.toLowerCase(),
        run: () => navigate({ to, params: { org, ...ref } }),
      }),
    ),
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
  return (
    <PathBar
      path={<ServicePath serviceRef={ref} />}
      label="Service"
      tabs={tabs.map(({ label, to, key }) => (
        <Link
          key={to}
          to={to}
          params={{ org, ...ref }}
          activeOptions={{ exact: label === "Overview", includeSearch: false }}
          title={`${label} (${key.toUpperCase()})`}
        >
          {label}
          {staged[label] && (
            <span
              className="ml-1.5 text-warn"
              role="img"
              aria-label=", changes waiting to apply"
              title="Changes waiting to apply"
            >
              <span className="dot" />
            </span>
          )}
          {label === "Monitor" && <ErrorCount count={errors} />}
          {label === "Monitor" && uptime && <Warning {...uptime} />}
          {label === "Settings" && domain && <Warning {...domain} />}
        </Link>
      ))}
      actions={<Actions serviceRef={ref} />}
    />
  );
}

/**
 * Project / service / environment, or Databases / name / environment for a
 * shared one. The name of the service is the page's heading.
 */
function ServicePath({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const place = useServicePlace();
  const view = useService(ref);
  const shared = useIsSharedDatabase(ref.project);
  const { services } = useEnvironment(ref);
  const state = serviceState(view);
  const serving = view.service.active_release;
  const fine = state.tone === "ok";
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
      {shared ? (
        <Link
          to="/$org/databases"
          params={{ org }}
          search={{ environment: ref.environment }}
          className="mr-1.5 hover:underline"
        >
          Databases
        </Link>
      ) : (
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
      )}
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
                      to={samePlace(place, s).to}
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
              to={twin ? samePlace(place, twin.view).to : "."}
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
