import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useAddDomain } from "../../data/mutations";
import { queries, useProjectTree } from "../../data/queries";
import type { Domain, DomainPath, ServiceRef } from "../../data/types";
import { Dialog } from "../../ui/Dialog";
import { shellArg } from "../../ui/format";
import { Footer, invalid, useValidation } from "../create/form";
import { providers, useDNSZones } from "../dns/data";
import { defaultName, defaultZone, takenBy } from "./defaultZone";
import { Moving, pathCli, StripPrefix } from "./PathForm";
import { useSetPath } from "./pathActions";
import {
  goesTo,
  pathAbove,
  same,
  servicesOf,
  splitAddress,
  toName,
} from "./paths";

/**
 * Adds a hostname, or a path of another service's (typed as
 * shop.example.com/api) in the environment or another project: your own
 * (you create its DNS record), or from a zone connected to Dock, whose
 * records Dock creates: through the server's tunnel in a Cloudflare zone
 * (ADR 0036), A/AAAA records to its addresses in another provider's. The
 * zone choice only shows once a zone is connected. onAdded gets the new
 * domain once it is added, onAddedPath the path.
 */
export default function AddDomainDialog({
  serviceRef: ref,
  onClose,
  onAdded,
  onAddedPath,
}: {
  serviceRef: ServiceRef;
  onClose: () => void;
  onAdded: (domain: Domain) => void;
  onAddedPath: (path: DomainPath) => void;
}) {
  const add = useAddDomain();
  const addPath = useSetPath();
  const [stripped, setStripped] = useState<boolean>();
  const zones = useDNSZones().data ?? [];
  const [mode, setMode] = useState<"own" | "zone">("own");
  const [hostname, setHostname] = useState("");
  const [redirect, setRedirect] = useState("");
  const { domains, environment } = useSuspenseQuery({
    ...queries.overview(ref.project),
    select: (o) => ({
      domains: o.environments.flatMap((e) =>
        e.services.flatMap((s) => s.domains),
      ),
      environment: o.environments.find(
        (e) => e.environment.name === ref.environment,
      )?.environment,
    }),
  }).data;
  const elsewhere = servicesOf(
    useProjectTree().filter((p) => p.project.name !== ref.project),
  ).flatMap((s) => s.domains);
  const [name, setName] = useState(() => defaultName(environment));
  const [zone, setZone] = useState("");
  const picked =
    zone ||
    defaultZone(
      zones.map((z) => z.name),
      ref,
      domains,
    );
  const sub = name
    .trim()
    .replace(/\.$/, "")
    .replace(new RegExp(`(^|\\.)${picked.replaceAll(".", "\\.")}$`), "");
  const canZone = zones.length > 0;
  const fromZone = canZone && mode === "zone";
  const provider = zones.find((z) => z.name === picked)?.provider;
  const viaTunnel = provider === "cloudflare";
  const address = splitAddress(hostname);
  const host = fromZone ? (sub ? `${sub}.${picked}` : picked) : address.host;
  const target = fromZone ? "" : redirect.trim();
  const pending = add.isPending || addPath.isPending;
  const flags = `-s ${ref.service} -e ${ref.environment}`;
  const v = useValidation();
  const path = fromZone ? "" : address.path;
  const on = path
    ? [
        ...domains.filter((d) => d.environment === ref.environment),
        ...elsewhere,
      ].find((d) => d.hostname === address.host)
    : undefined;
  const taken = on?.paths?.find((p) => p.path === path);
  const strip = stripped ?? taken?.strip_prefix ?? false;
  const moves = !!taken && !!on && !same(goesTo(taken, on), ref);
  const isOwn = on?.project === ref.project && on.service === ref.service;
  const onName =
    on?.project === ref.project
      ? on.service
      : `${on?.service} in ${on?.project}`;
  const pathError =
    path && !on
      ? `${address.host} isn't a domain in ${ref.environment} or of another project you can see. Add it first, to the service that gets the rest of it.`
      : on?.redirect_to
        ? `${address.host} redirects to ${on.redirect_to}. Add the path to that one.`
        : isOwn && on && !pathAbove(path, on.paths ?? [])
          ? taken
            ? `${path} goes to ${toName(taken)}. Remove that path and ${ref.service} gets it, as ${address.host} is its own.`
            : `${path} already goes to ${ref.service}, as ${address.host} is its own. Add it to the service that should get it.`
          : undefined;
  const hostError =
    pathError ??
    (path ? undefined : takenBy(host, domains)) ??
    v.required(!host, "Enter a hostname.");
  const option = (on: boolean) =>
    `flex gap-2.5 rounded-ctl border p-2.5 ${on ? "border-edge bg-sel" : "border-line"}`;
  return (
    <Dialog
      title={`Add a domain or path to ${ref.service}`}
      onClose={onClose}
      wide
    >
      <form
        ref={v.form}
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!host && !hostError)) return;
          if (path) {
            addPath.mutate(
              {
                ref,
                domainProject: on?.project ?? ref.project,
                hostname: address.host,
                path,
                strip_prefix: strip,
                move: moves,
              },
              {
                onSuccess: (added) => {
                  onAddedPath(added.path);
                  onClose();
                },
              },
            );
            return;
          }
          add.mutate(
            {
              ref,
              hostname: host,
              ...(target && { redirect_to: target }),
              ...(fromZone && { dns: true }),
            },
            {
              onSuccess: (added) => {
                onAdded(added.domain);
                onClose();
              },
            },
          );
        }}
      >
        <label className={canZone ? option(!fromZone) : "flex"}>
          <input
            type="radio"
            name="mode"
            hidden={!canZone}
            checked={!fromZone}
            onChange={() => setMode("own")}
          />
          <span className="flex min-w-0 flex-1 flex-col gap-2">
            <span>
              Your own hostname, or a path of one already in Dock
              <span className="block text-mut">
                You point a hostname's DNS here; until it resolves, its row
                shows the record.
              </span>
            </span>
            {!fromZone && (
              <span className="flex flex-wrap gap-2">
                <input
                  aria-label="Hostname"
                  aria-invalid={!!hostError}
                  data-autofocus
                  value={hostname}
                  onChange={(e) => setHostname(e.target.value)}
                  placeholder="app.example.com or shop.example.com/api"
                  className={`field min-w-0 flex-[1_1_220px] font-mono ${invalid(hostError)}`}
                />
                {!path && (
                  <label className="flex min-w-0 basis-full items-center gap-2 text-mut">
                    Redirect to
                    <input
                      title="Permanently redirect to this hostname instead of serving the service"
                      value={redirect}
                      onChange={(e) => setRedirect(e.target.value)}
                      placeholder="optional, like example.com"
                      className="field min-w-0 flex-1 font-mono"
                    />
                  </label>
                )}
                {hostError && (
                  <span role="alert" className="basis-full text-xs text-fail">
                    {hostError}
                  </span>
                )}
              </span>
            )}
          </span>
        </label>
        {on && !pathError && (
          <div className="flex flex-col gap-2.5">
            <p>
              {on.hostname} is a domain of {onName}.{" "}
              <span className="font-mono">{path}</span> and everything under it
              goes to {ref.service}, the rest stays there.
            </p>
            <StripPrefix
              hostname={on.hostname}
              path={path}
              service={ref.service}
              checked={strip}
              onChange={setStripped}
            />
            {moves && (
              <Moving path={path} from={toName(taken)} to={ref.service} />
            )}
          </div>
        )}
        {canZone && (
          <label className={option(fromZone)}>
            <input
              type="radio"
              name="mode"
              checked={fromZone}
              onChange={() => setMode("zone")}
            />
            <span className="flex min-w-0 flex-1 flex-col gap-2">
              <span>
                From a connected zone
                <span className="block text-mut">
                  Dock creates the record: through the server's tunnel in a
                  Cloudflare zone, an A/AAAA to its addresses in another.
                </span>
              </span>
              {fromZone && (
                <>
                  <span className="flex flex-wrap items-center gap-2">
                    <input
                      aria-label="Name"
                      aria-invalid={!!hostError}
                      data-autofocus
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      placeholder={
                        viaTunnel
                          ? "shop, * for every subdomain, or empty for the zone"
                          : "shop, or empty for the zone"
                      }
                      className={`field min-w-0 flex-[1_1_180px] font-mono ${invalid(hostError)}`}
                    />
                    <span className="text-mut">.</span>
                    <select
                      aria-label="Zone"
                      value={picked}
                      onChange={(e) => setZone(e.target.value)}
                      className="field font-mono"
                    >
                      {zones.map((z) => (
                        <option key={z.name} value={z.name}>
                          {z.name} ·{" "}
                          {z.provider === "cloudflare"
                            ? "Cloudflare"
                            : providers[z.provider].title}
                        </option>
                      ))}
                    </select>
                    {hostError && (
                      <span
                        role="alert"
                        className="basis-full text-xs text-fail"
                      >
                        {hostError}
                      </span>
                    )}
                  </span>
                  <span className="text-mut">
                    {viaTunnel
                      ? "Through the server's Cloudflare tunnel."
                      : `An A/AAAA record to the server's public addresses, at ${provider ? providers[provider].title : "the provider"}.`}
                  </span>
                </>
              )}
            </span>
          </label>
        )}
        <Footer
          className="mt-1"
          submit={
            pending
              ? fromZone
                ? "Setting up…"
                : "Adding…"
              : moves
                ? `Move ${path} to ${ref.service}`
                : `Add ${path ? address.host + path : host || "domain"}`
          }
          pending={pending}
          problem={v.problem([!host && "a hostname"], !!hostError)}
          error={path ? addPath.error : add.error}
          cli={[
            path
              ? pathCli({
                  to: ref,
                  here: ref.project,
                  hostname: address.host,
                  path,
                  strip,
                  moves,
                })
              : `dock domain add ${host ? shellArg(host) : "<host>"}${target ? ` --redirect-to ${target}` : ""}${fromZone ? " --dns" : ""} ${flags}`,
          ]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
