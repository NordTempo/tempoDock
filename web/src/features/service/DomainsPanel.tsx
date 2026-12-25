import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { lazy, type ReactNode, Suspense, useState } from "react";
import { api, body } from "../../api/client";
import {
  useAction,
  useGenerateDomain,
  useRemoveDomain,
} from "../../data/mutations";
import { domainNeedsAttention } from "../../data/problems";
import {
  findService,
  listenPort,
  queries,
  servicePath,
  useEnvironment,
  useService,
} from "../../data/queries";
import type { Domain, DomainPath, ServiceRef } from "../../data/types";
import { watchQuery } from "../../data/watch";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { ago, isoDay, isWildcard, shellArg } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  CopyButton,
  ErrorText,
  Long,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Panel,
  Scroll,
  StateText,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import { SettingsSection } from "../../ui/sections";
import { domainState } from "../../ui/status";
import { daysLeft } from "../certificates/data";
import { providers } from "../dns/data";
import { AccessRow } from "./AccessLine";
import { useAccess } from "./access";
import { PathRow, PathsOfDomain } from "./PathRows";
import { pathsTo, takenDown } from "./paths";

const AddDomainDialog = lazy(() => import("./AddDomainDialog"));

function addedNotice(d: Domain, service: string) {
  const record = d.dns_records?.[0];
  if (d.status === "active")
    return `Added ${d.hostname}: it serves ${service} now`;
  if (d.dns)
    return d.dns.provider === "cloudflare"
      ? `Added ${d.hostname}: Dock is routing it through Cloudflare`
      : `Added ${d.hostname}: Dock is adding its records at ${dnsTitle(d.dns)}`;
  if (d.verification)
    return `Added ${d.hostname}: create the TXT record shown below to verify it`;
  if (d.status === "error")
    return `Added ${d.hostname}, but ${d.status_reason ?? "it can't be served yet"}`;
  if (d.status === "issuing_certificate")
    return `Added ${d.hostname}: DNS ok, issuing its certificate`;
  return `Added ${d.hostname}: create ${record ? `${record.type} ${record.value}` : "its DNS record"} at your DNS provider`;
}

/**
 * Settings' Domains section: one table of the service's domains, each with
 * the paths of it that go to other services, and the paths of others'
 * domains that come here; then who can open them. A domain still waiting
 * for DNS, verification or its certificate opens its records and "Check
 * again" under its row. A domain added here is marked in the list; its
 * notice waits for Dock's first DNS check, so it says what the row says.
 */
export function DomainsPanel({
  serviceRef: ref,
  headers,
}: {
  serviceRef: ServiceRef;
  /** The Security headers row (SettingsPanel's), under who can open them. */
  headers?: ReactNode;
}) {
  const { service, domains } = useService(ref);
  const { services } = useEnvironment(ref);
  const received = pathsTo(services, ref.service);
  const access = useAccess(ref).data?.mode;
  const port = listenPort(service);
  const [added, setAdded] = useState<string | null>(null);
  const client = useQueryClient();
  const waiting = domains.filter(
    (d) => domainNeedsAttention(d) || d.verification || d.status === "added",
  );

  return (
    <SettingsSection
      id="domains"
      title="Domains"
      actions={
        <AddDomain
          serviceRef={ref}
          hasGenerated={domains.some((d) => d.generated)}
          onAddedPath={(p) => setAdded(`${p.hostname}${p.path}`)}
          onAdded={(d) => {
            setAdded(d.hostname);
            if (d.status === "added" && !d.dns && !d.verification) {
              let listed = false;
              watchQuery(
                client,
                queries.overview(ref.project).queryKey,
                (overview) => {
                  const now = findService(overview, ref)?.domains.find(
                    (x) => x.hostname === d.hostname,
                  );
                  if (!now) return listed;
                  listed = true;
                  if (now.status === "added") return false;
                  notify(
                    addedNotice(now, ref.service),
                    now.status === "error" ? "fail" : "ok",
                  );
                  return true;
                },
              );
            } else
              notify(
                addedNotice(d, ref.service),
                d.status === "error" ? "fail" : "ok",
              );
          }}
        />
      }
    >
      <div className="flex flex-col gap-3">
        {domains.length + received.length === 0 ? (
          <p className="py-2 text-mut">
            No domains, so nothing outside reaches it. Other services do at{" "}
            <span className="font-mono text-fg">
              {service.name}:{port}
            </span>
            .
          </p>
        ) : (
          <Panel className="@container">
            <table>
              <thead>
                <tr>
                  <th>Hostname</th>
                  <th>Status</th>
                  <th className="@max-[780px]:hidden">Goes to</th>
                  <th>
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {domains.map((d) => (
                  <DomainRow
                    key={d.hostname}
                    serviceRef={ref}
                    domain={d}
                    port={port}
                    fresh={d.hostname === added}
                    waiting={waiting.includes(d)}
                    access={access}
                  />
                ))}
                {received.map((p) => (
                  <PathRow
                    key={p.hostname + p.path}
                    serviceRef={ref}
                    path={p}
                    access={access}
                    fresh={p.hostname + p.path === added}
                    received
                  />
                ))}
              </tbody>
            </table>
          </Panel>
        )}
        <dl className="props">
          <AccessRow serviceRef={ref} />
          {headers}
        </dl>
      </div>
    </SettingsSection>
  );
}

function AddDomain({
  serviceRef: ref,
  hasGenerated,
  onAdded,
  onAddedPath,
}: {
  serviceRef: ServiceRef;
  hasGenerated: boolean;
  onAdded: (domain: Domain) => void;
  onAddedPath: (path: DomainPath) => void;
}) {
  const generate = useGenerateDomain();
  const [open, setOpen] = useState(false);
  useShortcuts([
    { key: "n", label: "add domain or path", run: () => setOpen(true) },
  ]);
  const flags = `-s ${ref.service} -e ${ref.environment}`;
  return (
    <>
      <Button onClick={() => setOpen(true)}>
        Add domain or path <kbd>N</kbd>
      </Button>
      {!hasGenerated && (
        <Act
          cli={`dock domain generate ${flags}`}
          disabled={generate.isPending}
          onClick={() => generate.mutate(ref)}
        >
          Generate one
        </Act>
      )}
      <ErrorText error={generate.error} />
      {open && (
        <Suspense fallback={null}>
          <AddDomainDialog
            serviceRef={ref}
            onClose={() => setOpen(false)}
            onAdded={onAdded}
            onAddedPath={onAddedPath}
          />
        </Suspense>
      )}
    </>
  );
}

const dnsTitle = (dns: NonNullable<Domain["dns"]>) =>
  dns.provider === "cloudflare" ? "Cloudflare" : providers[dns.provider].title;

function routedWords(dns: NonNullable<Domain["dns"]>) {
  if (dns.provider !== "cloudflare") {
    const at = dnsTitle(dns);
    switch (dns.status) {
      case "pending":
      case "external":
        return `Dock is adding its A/AAAA records at ${at}.`;
      case "ready":
        return `Dock pointed it at the server's addresses at ${at}.`;
      case "error":
        return `Dock couldn't change its records at ${at}: ${dns.reason ?? "an operator can retry in Console › DNS"}`;
      case "deleting":
        return `Dock is removing its records at ${at}.`;
    }
  }
  switch (dns.status) {
    case "pending":
      return "Dock is setting up its route through the server's Cloudflare tunnel.";
    case "ready":
      return "Dock routed it through the server's Cloudflare tunnel.";
    case "external":
      return "Its CNAME, made outside Dock, already points at the server's tunnel.";
    case "error":
      return `Dock couldn't route it through the server's tunnel: ${dns.reason ?? "an operator can retry in Console › DNS"}`;
    case "deleting":
      return "Dock is removing its route.";
  }
}

const useCheckDomain = () =>
  useAction(
    ({ ref, hostname }: { ref: ServiceRef; hostname: string }) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/domains/{hostname}/check",
          { params: { path: { ...servicePath(ref), hostname } } },
        ),
      ),
    () => [],
  );

function DnsSteps({
  serviceRef: ref,
  domain,
}: {
  serviceRef: ServiceRef;
  domain: Domain;
}) {
  const check = useCheckDomain();
  const proof = domain.verification;
  const records = [...(proof ? [proof] : []), ...(domain.dns_records ?? [])];
  const resolved = domain.resolved_ips ?? [];
  const error = domain.status === "error";
  const steps = [
    ...(proof ? ["Verify"] : []),
    "Waiting for DNS",
    "Issuing certificate",
    "Active",
  ];
  const step = proof
    ? 1
    : domain.status === "waiting_for_dns" || domain.status === "added"
      ? 1
      : domain.status === "issuing_certificate"
        ? 2
        : 3;
  return (
    <section
      aria-label={`What ${domain.hostname} still needs`}
      className="flex flex-col gap-3 py-1.5"
    >
      <div className="flex flex-wrap items-baseline gap-x-3.5 gap-y-1.5">
        <ol
          aria-label="Progress"
          className="flex flex-wrap items-center gap-x-2 gap-y-1.5 text-xs"
        >
          {steps.map((label, i) => (
            <li key={label} className="flex items-center gap-2">
              {i > 0 && (
                <span aria-hidden className="text-faint">
                  →
                </span>
              )}
              <span
                aria-current={i + 1 === step ? "step" : undefined}
                className={
                  i + 1 === step
                    ? error
                      ? "text-fail"
                      : "text-warn"
                    : i + 1 < step
                      ? "text-mut"
                      : "text-faint"
                }
              >
                {label}
              </span>
            </li>
          ))}
        </ol>
        <span className="ml-auto flex items-center gap-2.5">
          {domain.checked_at && (
            <span className="text-mut">Checked {ago(domain.checked_at)}</span>
          )}
          <Act
            small
            cli={`dock domain check ${shellArg(domain.hostname)} -s ${ref.service} -e ${ref.environment}`}
            disabled={check.isPending}
            onClick={() => check.mutate({ ref, hostname: domain.hostname })}
          >
            Check again
          </Act>
        </span>
      </div>
      <ErrorText error={check.error} />
      {domain.dns ? (
        <p className={domain.dns.status === "error" ? "text-fail" : ""}>
          {routedWords(domain.dns)}{" "}
          <span className="text-mut">Zone {domain.dns.zone}.</span>
          {error && domain.status_reason && (
            <span className="block text-fail">{domain.status_reason}</span>
          )}
        </p>
      ) : error ? (
        <p className="text-fail">
          {domain.status_reason ?? "The certificate could not be issued."}
        </p>
      ) : proof ? (
        <p>
          Create the TXT record to prove you control this hostname
          {records.length > 2
            ? ", and one of the others to point it here"
            : records.length > 1
              ? ", and the other to point it here"
              : ""}
          . Dock routes it once it finds the TXT record.
          {domain.status_reason && (
            <span className="block text-mut">{domain.status_reason}</span>
          )}
        </p>
      ) : (
        <p>
          Create {records.length > 1 ? "one of these records" : "this record"}{" "}
          at your DNS provider. Nothing else is needed; the certificate is
          issued automatically once it resolves.
        </p>
      )}
      {records.length > 0 && !domain.dns && (
        <Scroll>
          <table className="font-mono">
            <thead>
              <tr>
                <th>Type</th>
                <th>
                  Name<span className="@min-[780px]:hidden"> and value</span>
                </th>
                <th className="@max-[780px]:hidden">Value</th>
              </tr>
            </thead>
            <tbody>
              {records.map((r) => (
                <tr key={`${r.type} ${r.value}`}>
                  <td>{r.type}</td>
                  <td className="@max-[780px]:w-full @max-[780px]:wrap-anywhere @max-[780px]:whitespace-normal">
                    {r.name} <CopyButton text={r.name} />
                    <span className="mt-1.5 block @min-[780px]:hidden">
                      {r.value} <CopyButton text={r.value} />
                    </span>
                  </td>
                  <td className="w-full @max-[780px]:hidden">
                    {r.value} <CopyButton text={r.value} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Scroll>
      )}
      {domain.checked_at && (
        <div className="flex flex-wrap gap-x-6 gap-y-1">
          <span className="text-mut">Resolves now to</span>
          <span className="font-mono">
            {resolved.length ? (
              <>
                <span className="text-fail">✕</span> {resolved.join(", ")}
              </>
            ) : (
              <span className="text-mut">nothing yet</span>
            )}
          </span>
          {!error && domain.status_reason && (
            <span className="text-mut">{domain.status_reason}</span>
          )}
        </div>
      )}
    </section>
  );
}

function lastCheck(d: Domain) {
  if (!d.checked_at) return undefined;
  const ips = d.resolved_ips ?? [];
  return `DNS checked ${ago(d.checked_at)}, resolved to ${ips.length ? ips.join(", ") : "nothing"}`;
}

function detail(d: Domain) {
  if (d.dns && d.status !== "active") {
    if (d.dns.status === "error")
      return `${dnsTitle(d.dns)}: ${d.dns.reason ?? "error"}`;
    if (d.status === "error") return d.status_reason ?? "error";
    return d.dns.provider === "cloudflare"
      ? `through the tunnel · Cloudflare ${d.dns.status}`
      : `A/AAAA at ${dnsTitle(d.dns)} · ${d.dns.status}`;
  }
  if (d.verification && d.status !== "error") {
    return `not routed · needs TXT ${d.verification.name}`;
  }
  switch (d.status) {
    case "active":
      if (d.dns) return "through the server's Cloudflare tunnel";
      if (d.certificate) return "served";
      return d.generated
        ? "generated · certificate issued"
        : "certificate issued";
    case "issuing_certificate":
      return "DNS ok · issuing the certificate";
    case "added":
      return "checking DNS";
    case "waiting_for_dns": {
      const record = d.dns_records?.[0];
      const ips = d.resolved_ips ?? [];
      return `needs ${record ? `${record.type} ${record.value}` : "a DNS record"}${ips.length ? `, resolves to ${ips.join(", ")}` : ""}`;
    }
    case "error":
      return d.status_reason ?? "error";
  }
}

/**
 * The uploaded certificate a domain is served with (ADR 0112): until
 * when, in the warning colour within 30 days, and a link to Settings ›
 * Certificates, where it is replaced.
 */
function OwnCertificate({
  cert,
}: {
  cert: NonNullable<Domain["certificate"]>;
}) {
  const org = useOrg();
  const soon = daysLeft(cert.not_after) <= 30;
  return (
    <>
      {" · "}
      <span className={soon ? "text-warn" : ""}>
        own certificate until {isoDay(cert.not_after)}
      </span>
      {" · "}
      <Link
        to="/$org/settings/certificates"
        params={{ org }}
        className="text-info no-underline hover:underline"
      >
        Certificates
      </Link>
    </>
  );
}

function DomainRow({
  serviceRef: ref,
  domain: d,
  port,
  fresh,
  waiting,
  access,
}: {
  serviceRef: ServiceRef;
  domain: Domain;
  port: number;
  fresh: boolean;
  waiting: boolean;
  access: DomainPath["access"] | undefined;
}) {
  const remove = useRemoveDomain();
  const check = useCheckDomain();
  const [confirming, setConfirming] = useState(false);
  const [adding, setAdding] = useState(false);
  const paths = d.paths ?? [];
  const hasPaths = !d.redirect_to && !isWildcard(d.hostname);
  const alsoDown = takenDown([d], ref.service);
  const flags = `-s ${ref.service} -e ${ref.environment}`;
  const goes = (
    <>
      {d.redirect_to ? `redirects to ${d.redirect_to}` : `:${port}`}
      {paths.length > 0 && " · everything else"}
      {waiting ? "" : ` · ${detail(d)}`}
      {d.certificate && <OwnCertificate cert={d.certificate} />}
    </>
  );
  const tone = d.status === "error" ? "text-fail" : "text-mut";
  return (
    <>
      <tr
        className={`${fresh ? "[&>td]:bg-sel" : ""} ${waiting ? "[&>td]:border-b-transparent" : ""}`}
      >
        <td className="font-mono @max-[780px]:w-full @max-[780px]:break-all @max-[780px]:whitespace-normal">
          <Long className="@max-[780px]:w-auto @max-[780px]:max-w-none max-w-[clamp(160px,47cqw,480px)]">
            {d.status === "active" && !isWildcard(d.hostname) ? (
              <a
                href={d.url}
                target="_blank"
                rel="noreferrer"
                className="no-underline hover:underline"
              >
                {d.hostname}
              </a>
            ) : (
              d.hostname
            )}
            {isWildcard(d.hostname) && (
              <span className="ml-2 font-sans text-mut">every subdomain</span>
            )}
          </Long>
          <span
            className={`block font-sans text-xs break-normal @min-[780px]:hidden ${tone}`}
          >
            {goes}
          </span>
        </td>
        <td>
          <StateText state={domainState(d)} />
        </td>
        <td
          className={`w-full whitespace-normal @max-[780px]:hidden ${tone}`}
          title={lastCheck(d)}
        >
          {goes}
        </td>
        <td className="py-1 text-right whitespace-nowrap">
          {hasPaths && !adding && (
            <Button
              small
              className="mr-1.5 @max-[780px]:hidden!"
              aria-label={`Add path to ${d.hostname}`}
              onClick={() => setAdding(true)}
            >
              Add path
            </Button>
          )}
          <MoreMenu label={`${d.hostname} actions`}>
            {(close) => (
              <>
                <MoreItem
                  close={close}
                  onClick={() => {
                    void navigator.clipboard.writeText(d.url);
                    notify(`Copied ${d.url}`);
                  }}
                >
                  Copy its address
                </MoreItem>
                <MoreItem
                  close={close}
                  cli={`dock domain check ${shellArg(d.hostname)} ${flags}`}
                  onClick={() =>
                    check.mutate(
                      { ref, hostname: d.hostname },
                      {
                        onSuccess: () =>
                          notify(`Checked the DNS of ${d.hostname}`),
                        onError: (e) => notify(e.message, "fail"),
                      },
                    )
                  }
                >
                  Check its DNS again
                </MoreItem>
                <MoreSeparator />
                <MoreItem
                  close={close}
                  danger
                  cli={`dock domain remove ${shellArg(d.hostname)} ${flags}`}
                  onClick={() => setConfirming(true)}
                >
                  Remove {d.hostname}…
                </MoreItem>
              </>
            )}
          </MoreMenu>
          {confirming && (
            <Confirm
              danger
              action={`Remove ${d.hostname}`}
              cli={`dock domain remove ${shellArg(d.hostname)} ${flags}`}
              pending={remove.isPending}
              error={remove.error}
              onConfirm={() =>
                remove.mutate(
                  { ref, hostname: d.hostname },
                  { onSuccess: () => setConfirming(false) },
                )
              }
              onCancel={() => {
                remove.reset();
                setConfirming(false);
              }}
            >
              Requests to <b>{d.hostname}</b> stop reaching {ref.service}
              {alsoDown && (
                <>
                  , and <b>{alsoDown}</b> stop too
                </>
              )}
              . You can add it again later.
            </Confirm>
          )}
        </td>
      </tr>
      {waiting && (
        <tr>
          <td colSpan={4} className="whitespace-normal">
            <DnsSteps serviceRef={ref} domain={d} />
          </td>
        </tr>
      )}
      {hasPaths && (
        <PathsOfDomain
          serviceRef={ref}
          hostname={d.hostname}
          paths={paths}
          access={access}
          adding={adding}
          onAdding={setAdding}
        />
      )}
    </>
  );
}
