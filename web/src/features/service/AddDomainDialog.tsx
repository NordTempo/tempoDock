import { useSuspenseQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useAddDomain } from "../../data/mutations";
import { queries } from "../../data/queries";
import type { Domain, ServiceRef } from "../../data/types";
import { Dialog } from "../../ui/Dialog";
import { shellArg } from "../../ui/format";
import { Footer, invalid, useValidation } from "../create/form";
import { providers, useDNSZones } from "../dns/data";
import { defaultName, defaultZone, takenBy } from "./defaultZone";

/**
 * Adds a hostname: your own (you create its DNS record), or from a zone
 * connected to Dock, whose records Dock creates: through the server's
 * tunnel in a Cloudflare zone (ADR 0036), A/AAAA records to its addresses
 * in another provider's. The zone choice only shows once a zone is
 * connected. onAdded gets the new domain once it is added.
 */
export default function AddDomainDialog({
  serviceRef: ref,
  onClose,
  onAdded,
}: {
  serviceRef: ServiceRef;
  onClose: () => void;
  onAdded: (domain: Domain) => void;
}) {
  const add = useAddDomain();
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
  const host = fromZone ? (sub ? `${sub}.${picked}` : picked) : hostname.trim();
  const target = fromZone ? "" : redirect.trim();
  const flags = `-s ${ref.service} -e ${ref.environment}`;
  const v = useValidation();
  const hostError =
    takenBy(host, domains) ?? v.required(!host, "Enter a hostname.");
  const option = (on: boolean) =>
    `flex gap-2.5 rounded-ctl border p-2.5 ${on ? "border-edge bg-sel" : "border-line"}`;
  return (
    <Dialog title={`Add a domain to ${ref.service}`} onClose={onClose} wide>
      <form
        ref={v.form}
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!!host && !hostError)) return;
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
              Your own hostname
              <span className="block text-mut">
                You point its DNS here; until it resolves, its row shows the
                record.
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
                  placeholder="app.example.com"
                  className={`field min-w-0 flex-[1_1_220px] font-mono ${invalid(hostError)}`}
                />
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
                {hostError && (
                  <span role="alert" className="basis-full text-xs text-fail">
                    {hostError}
                  </span>
                )}
              </span>
            )}
          </span>
        </label>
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
            add.isPending
              ? fromZone
                ? "Setting up…"
                : "Adding…"
              : `Add ${host || "domain"}`
          }
          pending={add.isPending}
          problem={v.problem([!host && "a hostname"], !!hostError)}
          error={add.error}
          cli={[
            `dock domain add ${host ? shellArg(host) : "<host>"}${target ? ` --redirect-to ${target}` : ""}${fromZone ? " --dns" : ""} ${flags}`,
          ]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}
