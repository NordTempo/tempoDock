import { Link } from "@tanstack/react-router";
import { useState } from "react";
import {
  listenPort,
  useEnvironment,
  useProjectTreeIf,
} from "../../data/queries";
import type { DomainPath, ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { copyText } from "../../ui/copyText";
import {
  Button,
  Confirm,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  StateText,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import { PathForm } from "./PathForm";
import { useRemovePath } from "./pathActions";
import {
  goesTo,
  ofName,
  ownAccess,
  pathAbove,
  pathState,
  pathsOf,
  same,
  servicesOf,
  toName,
} from "./paths";

/** Past this many a domain's paths fold after the first SHOWN. */
const FOLD_PAST = 8;
const SHOWN = 6;

/**
 * A domain's paths as rows under its own, and the form that adds one,
 * which opens right under the domain (`adding`).
 */
export function PathsOfDomain({
  serviceRef: ref,
  hostname,
  paths,
  access,
  adding,
  onAdding,
}: {
  serviceRef: ServiceRef;
  hostname: string;
  paths: readonly DomainPath[];
  /** Who can open the domain, to name the paths that differ. */
  access: DomainPath["access"] | undefined;
  adding: boolean;
  onAdding: (adding: boolean) => void;
}) {
  const [all, setAll] = useState(false);
  const [added, setAdded] = useState<string>();
  const folds = paths.length > FOLD_PAST && !all;
  const shown = folds
    ? paths.filter((p, i) => i < SHOWN || p.path === added)
    : paths;
  return (
    <>
      {adding && (
        <tr>
          <td colSpan={4} className="pl-[18px]! whitespace-normal">
            <PathForm
              env={ref}
              hostname={hostname}
              owner={ref.service}
              paths={paths}
              onDone={(saved) => {
                if (saved) setAdded(saved.path);
                onAdding(false);
              }}
            />
          </td>
        </tr>
      )}
      {shown.map((p) => (
        <PathRow
          key={p.path}
          path={p}
          serviceRef={ref}
          access={access}
          fresh={p.path === added}
        />
      ))}
      {folds && (
        <tr>
          <td colSpan={4} className="pl-[18px]!">
            <Button small onClick={() => setAll(true)}>
              {paths.length - shown.length} more paths
            </Button>
          </td>
        </tr>
      )}
      {!adding && (
        <tr className="@min-[780px]:hidden">
          <td colSpan={4} className="pl-[18px]!">
            <Button
              small
              aria-label={`Add path to ${hostname}`}
              onClick={() => onAdding(true)}
            >
              Add path
            </Button>
          </td>
        </tr>
      )}
    </>
  );
}

/**
 * One path: under its domain, on the page of the domain's service, or
 * (`received`) with its hostname on the page of the service it goes to.
 */
export function PathRow({
  serviceRef: ref,
  path: p,
  access,
  fresh = false,
  received = false,
}: {
  /** The service whose page this is. */
  serviceRef: ServiceRef;
  path: DomainPath;
  /** Who can open the service whose page this is. */
  access: DomainPath["access"] | undefined;
  fresh?: boolean;
  received?: boolean;
}) {
  const org = useOrg();
  const inEnvironment = useEnvironment(ref).services;
  const everywhere = useProjectTreeIf(!!p.other_project);
  const services = p.other_project ? servicesOf(everywhere) : inEnvironment;
  const goal = received ? ref : goesTo(p, ref);
  const to = services.find(({ service: s }) =>
    same({ ...s, service: s.name }, goal),
  );
  const paths = pathsOf(services, p.hostname);
  const above = pathAbove(p.path, paths);
  const getter = received ? ref.service : toName(p);
  const rest = received ? ofName(p) : p.domain_service;
  const next = above ? toName(above) : rest;
  // Changing a path takes both services, which are both shown to you.
  const domainEnv =
    received && p.other_project
      ? p.domain_project && p.domain_environment
        ? { project: p.domain_project, environment: p.domain_environment }
        : undefined
      : { project: ref.project, environment: ref.environment };
  const stays = !!above && !!domainEnv && same(goesTo(above, domainEnv), goal);
  const [changing, setChanging] = useState(false);
  const [removing, setRemoving] = useState(false);
  const remove = useRemovePath();
  const address = `${p.hostname}${p.path}`;
  const removeCli = `dock domain remove ${address} -s ${ref.service} -e ${ref.environment}`;
  const state = pathState(p, to);
  const port = to ? `:${listenPort(to.service)}` : "";
  const words = [
    received && `the rest goes to ${rest}`,
    p.strip_prefix && `without ${p.path}`,
    ownAccess(p, access),
  ].filter(Boolean);
  const goes = (
    <>
      {!received && (
        <>
          {goal ? (
            <Link
              to="/$org/$project/$environment/$service/settings"
              params={{ org, ...goal }}
              hash="domains"
              className="text-fg no-underline hover:underline"
            >
              {getter}
            </Link>
          ) : (
            getter
          )}{" "}
        </>
      )}
      {[port, ...words].filter(Boolean).join(" · ")}
    </>
  );
  return (
    <>
      <tr className={fresh ? "[&>td]:bg-sel" : ""}>
        <td
          className={`font-mono @max-[780px]:w-full @max-[780px]:break-all @max-[780px]:whitespace-normal ${received ? "" : "pl-[18px]!"}`}
        >
          {state.tone === "ok" ? (
            <a
              href={p.url}
              target="_blank"
              rel="noreferrer"
              className="no-underline hover:underline"
            >
              {received ? address : p.path}
            </a>
          ) : received ? (
            address
          ) : (
            p.path
          )}
          <span className="block font-sans text-xs break-normal text-mut @min-[780px]:hidden">
            {goes}
          </span>
        </td>
        <td>
          <StateText state={state} />
        </td>
        <td className="w-full whitespace-normal text-mut @max-[780px]:hidden">
          {goes}
        </td>
        <td className="py-1 text-right">
          <MoreMenu label={`${address} actions`}>
            {(close) => (
              <>
                <MoreItem
                  close={close}
                  onClick={async () => {
                    if (await copyText(p.url)) notify(`Copied ${p.url}`);
                  }}
                >
                  Copy its address
                </MoreItem>
                {goal && domainEnv && (
                  <MoreItem close={close} onClick={() => setChanging(true)}>
                    Change {p.path}…
                  </MoreItem>
                )}
                <MoreSeparator />
                <MoreItem
                  close={close}
                  danger
                  cli={removeCli}
                  onClick={() => setRemoving(true)}
                >
                  Remove {p.path}…
                </MoreItem>
              </>
            )}
          </MoreMenu>
          {removing && (
            <Confirm
              danger
              action={`Remove ${address}`}
              cli={removeCli}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(
                  { ref, hostname: p.hostname, path: p.path },
                  { onSuccess: () => setRemoving(false) },
                )
              }
              onCancel={() => {
                remove.reset();
                setRemoving(false);
              }}
            >
              Requests to <b>{address}</b>{" "}
              {stays
                ? `still go to ${getter}, by a shorter path.`
                : above && next === getter
                  ? `go where ${above.path} goes instead.`
                  : `go to ${next} instead of ${getter}.`}
            </Confirm>
          )}
        </td>
      </tr>
      {changing && domainEnv && (
        <tr>
          <td
            colSpan={4}
            className={`whitespace-normal ${received ? "" : "pl-[18px]!"}`}
          >
            <PathForm
              env={domainEnv}
              hostname={p.hostname}
              owner={p.domain_service}
              paths={paths}
              path={p}
              to={received ? goal : undefined}
              onDone={() => setChanging(false)}
            />
          </td>
        </tr>
      )}
    </>
  );
}
