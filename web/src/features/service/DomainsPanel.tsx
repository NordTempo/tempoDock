import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { lazy, type ReactNode, Suspense, useState } from "react";
import { useGenerateDomain, useRemoveDomain } from "../../data/mutations";
import { domainNeedsAttention } from "../../data/problems";
import {
  findService,
  listenPort,
  queries,
  useEnvironment,
  useService,
} from "../../data/queries";
import type { Domain, DomainPath, ServiceRef } from "../../data/types";
import { watchQuery } from "../../data/watch";
import { useShortcuts } from "../../shell/keys";
import { useOrg } from "../../shell/location";
import { copyText } from "../../ui/copyText";
import { ago, isoDay, isWildcard, shellArg } from "../../ui/format";
import {
  Act,
  Button,
  Confirm,
  ErrorText,
  Long,
  MoreItem,
  MoreMenu,
  MoreSeparator,
  Panel,
  StateText,
} from "../../ui/kit";
import { notify } from "../../ui/notice";
import { domainState, homeOnly } from "../../ui/status";
import { daysLeft } from "../certificates/data";
import { LineBody } from "../settings/SettingsLine";
import { AccessRow } from "./AccessLine";
import { useAccess } from "./access";
import { DomainChecklist, dnsTitle, useCheckDomain } from "./DomainChecklist";
import { oldAddresses } from "./domainChecks";
import { OldAddressWords } from "./OldAddress";
import { PathRow, PathsOfDomain } from "./PathRows";
import { pathsTo, takenDown } from "./paths";

const AddDomainDialog = lazy(() => import("./AddDomainDialog"));

function addedNotice(d: Domain, service: string) {
  const record = d.dns_records?.[0];
  if (d.status === "active")
    return `Added ${d.hostname}: it serves ${service} now${d.private ? ", on your network" : ""}`;
  if (homeOnly(d))
    return `Added ${d.hostname}: only your network can open it, and ${d.status === "error" ? "it needs a certificate" : "Dock is getting its certificate"}`;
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

const needsDeploy = {
  tone: "warn",
  glyph: "▲",
  label: "needs a deploy",
} as const;

/**
 * Settings' Domains section: one table of the service's domains, each with
 * the paths of it that go to other services, and the paths of others'
 * domains that come here; then who can open them. A domain still waiting
 * for DNS, verification or its certificate, or for an app to be deployed
 * again with it, opens its checklist under its row. What runs with an old
 * address while no domain is left is said under the table. A domain added
 * here is marked in the list; its notice waits for Dock's first DNS check,
 * so it says what the row says.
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
  const old = oldAddresses(services, ref.service);
  const waiting = domains.filter(
    (d) =>
      domainNeedsAttention(d) ||
      d.verification ||
      d.status === "added" ||
      d.status === "issuing_certificate" ||
      old.some((o) => o.address === d.hostname),
  );

  return (
    <LineBody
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
                    domainState(now).tone === "fail" ? "fail" : "ok",
                  );
                  return true;
                },
              );
            } else
              notify(
                addedNotice(d, ref.service),
                domainState(d).tone === "fail" ? "fail" : "ok",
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
        {old
          .filter((o) => !o.address)
          .map((o) => (
            <p key={o.service}>
              <span aria-hidden className="text-warn">
                ▲
              </span>{" "}
              {o.service} <OldAddressWords start="still" old={o} />
            </p>
          ))}
        <dl className="props">
          <AccessRow serviceRef={ref} />
          {headers}
        </dl>
      </div>
    </LineBody>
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
      if (d.dns)
        return d.dns.provider === "cloudflare"
          ? "through the server's Cloudflare tunnel"
          : `A/AAAA at ${dnsTitle(d.dns)}`;
      if (d.certificate || d.url.startsWith("http:")) return "served";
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
  const { domains } = useService(ref);
  const { services } = useEnvironment(ref);
  const users = services
    .flatMap((s) => s.address_uses ?? [])
    .filter(
      (u) =>
        u.of === ref.service &&
        (u.current ? u.address : u.running) === d.hostname,
    );
  const last = !domains.some(
    (x) => x.hostname !== d.hostname && !x.redirect_to,
  );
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
      {homeOnly(d) && " · only on your network"}
      {waiting ? "" : ` · ${detail(d)}`}
      {d.certificate && <OwnCertificate cert={d.certificate} />}
    </>
  );
  const tone = domainState(d).tone === "fail" ? "text-fail" : "text-mut";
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
          <StateText
            state={
              waiting && d.status === "active" ? needsDeploy : domainState(d)
            }
          />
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
                  onClick={async () => {
                    if (await copyText(d.url)) notify(`Copied ${d.url}`);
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
              {users.length > 0 && (
                <span className="mt-2 block">
                  <b>{[...new Set(users.map((u) => u.service))].join(", ")}</b>{" "}
                  {new Set(users.map((u) => u.service)).size > 1
                    ? "keep"
                    : "keeps"}{" "}
                  it in {[...new Set(users.map((u) => u.variable))].join(", ")}{" "}
                  until a redeploy
                  {last && ", which fails while no domain is left"}.
                </span>
              )}
            </Confirm>
          )}
        </td>
      </tr>
      {waiting && (
        <tr>
          <td colSpan={4} className="whitespace-normal">
            <DomainChecklist serviceRef={ref} domain={d} />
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
