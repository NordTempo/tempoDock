import { Fragment, type ReactNode } from "react";
import { api, body } from "../../api/client";
import { useAction } from "../../data/mutations";
import { servicePath, useEnvironment, useService } from "../../data/queries";
import type { Domain, ServiceRef } from "../../data/types";
import { ago, isoDay, shellArg } from "../../ui/format";
import { Act, CopyButton, ErrorText, Glyph } from "../../ui/kit";
import { homeOnly, toneText } from "../../ui/status";
import { providers } from "../dns/data";
import {
  addressUsers,
  type Check,
  checkStates,
  domainChecks,
  oldAddresses,
} from "./domainChecks";
import { OldAddressWords, Redeploy } from "./OldAddress";

/** The DNS provider's name as people write it. */
export const dnsTitle = (dns: NonNullable<Domain["dns"]>) =>
  dns.provider === "cloudflare" ? "Cloudflare" : providers[dns.provider].title;

/** Has Dock look at a domain's TXT record, DNS and certificate now. */
export const useCheckDomain = () =>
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

/**
 * What a domain still needs, a line each: its TXT record, DNS, the
 * certificate, and every app that needs a redeploy to get its address.
 * DomainRow shows it while one of them isn't done.
 */
export function DomainChecklist({
  serviceRef: ref,
  domain: d,
}: {
  serviceRef: ServiceRef;
  domain: Domain;
}) {
  const check = useCheckDomain();
  const { service } = useService(ref);
  const { services, environment } = useEnvironment(ref);
  const { proof, dns, certificate } = domainChecks(d);
  const users = addressUsers(services, ref, d);
  const old = oldAddresses(services, ref.service).filter(
    (o) => o.address === d.hostname,
  );
  const again = (
    <Act
      small
      cli={`dock domain check ${shellArg(d.hostname)} -s ${ref.service} -e ${ref.environment}`}
      disabled={check.isPending}
      title={d.checked_at && `Checked ${ago(d.checked_at)}`}
      onClick={() => check.mutate({ ref, hostname: d.hostname })}
    >
      Check again
    </Act>
  );
  const records = d.dns ? [] : (d.dns_records ?? []);
  const everyone = records.find(
    (r) => r.value !== d.local_ip && !d.resolved_ips?.includes(r.value),
  );
  return (
    <section
      aria-label={`What ${d.hostname} still needs`}
      className="flex flex-col gap-2 py-1.5"
    >
      <ul className="grid grid-cols-[14px_fit-content(160px)_minmax(0,1fr)_auto] gap-x-2.5 gap-y-1.5 @max-[560px]:grid-cols-[14px_minmax(0,1fr)]">
        {proof && d.verification && (
          <Line check={proof} name="TXT record" action={again}>
            <Sentence>
              {d.status_reason || "Proves the name is yours. Create it:"}
            </Sentence>
            <span className="mt-1 grid gap-1">
              <Value text={d.verification.name} label="Copy name" />
              <Value text={d.verification.value} label="Copy value" />
            </span>
          </Line>
        )}
        <Line check={dns} name="DNS" action={!proof && dns !== "done" && again}>
          {d.dns ? (
            <>
              {routedWords(d.dns)}{" "}
              <span className="text-mut">Zone {d.dns.zone}.</span>{" "}
              {(d.dns.status === "ready" || d.dns.status === "external") &&
                dns !== "done" &&
                d.status_reason && <Sentence>{d.status_reason}</Sentence>}
            </>
          ) : homeOnly(d) ? (
            <>
              <span className="font-mono">{d.resolved_ips?.join(", ")}</span>
              {d.resolved_ips?.length ? ", " : ""}
              {environment.server} on your network.
              {everyone && (
                <span className="text-mut">
                  {" "}
                  For everyone, point it at{" "}
                  <span className="font-mono">{everyone.value}</span>.
                </span>
              )}
            </>
          ) : dns === "done" ? (
            <span className="text-mut">
              Points here{d.resolved_ips?.length ? ": " : ""}
              <span className="font-mono">{d.resolved_ips?.join(", ")}</span>
            </span>
          ) : dns === "running" ? (
            "Checking where it points"
          ) : d.private ? (
            <>
              <span className="font-mono">{d.resolved_ips?.join(", ")}</span>, a
              private address where {environment.server} doesn't answer. Change
              the record:
              <span className="mt-1 grid gap-1">
                {d.local_ip && (
                  <span>
                    For your network <Value type="A" text={d.local_ip} />
                  </span>
                )}
                {everyone && (
                  <span>
                    For everyone{" "}
                    <Value type={everyone.type} text={everyone.value} />
                  </span>
                )}
              </span>
            </>
          ) : (
            <>
              {!proof && (
                <Sentence>{d.status_reason || "No record yet"}</Sentence>
              )}
              {dns === "todo" && records.length > 0 && (
                <>
                  {" "}
                  Create{" "}
                  {records.map((r, i) => (
                    <Fragment key={`${r.type} ${r.value}`}>
                      {i > 0 && " or "}
                      <Value type={r.type} text={r.value} />
                    </Fragment>
                  ))}
                </>
              )}
            </>
          )}
        </Line>
        {certificate && (
          <Line check={certificate} name="Certificate">
            {certificate === "failed" || certificate === "todo" ? (
              <Sentence>{d.status_reason ?? "It could not be issued"}</Sentence>
            ) : (
              <span className="text-mut">
                {certificate === "later"
                  ? "Dock gets it once DNS is right"
                  : certificate === "running"
                    ? "Dock is getting it"
                    : d.certificate
                      ? `Your own, until ${isoDay(d.certificate.not_after)}`
                      : "Issued"}
              </span>
            )}
          </Line>
        )}
        {old.map((o) => (
          <Line
            key={o.service}
            check="todo"
            name={o.service}
            action={
              <Redeploy
                serviceRef={{ ...ref, service: o.service }}
                stateful={
                  !!services.find((s) => s.service.name === o.service)?.service
                    .stateful
                }
              />
            }
          >
            <OldAddressWords start="Still" old={o} />
          </Line>
        ))}
        {users.now.map((name) => (
          <Line key={name} check="done" name={name}>
            <span className="text-mut">Runs with this address</span>
          </Line>
        ))}
        {users.next.map((name) => (
          <Line key={name} check="later" name={name}>
            <span className="text-mut">Gets this address when it deploys</span>
          </Line>
        ))}
        {users.later.map((name) => (
          <Line key={name} check="later" name={name}>
            <span className="text-mut">
              {name === service.name ? "Its" : `${service.name}'s`} address once
              this works. Redeploy it then
            </span>
          </Line>
        ))}
      </ul>
      <ErrorText error={check.error} />
    </section>
  );
}

function Line({
  check,
  name,
  action,
  children,
}: {
  check: Check;
  name: string;
  action?: ReactNode;
  children: ReactNode;
}) {
  const { tone, glyph, label } = checkStates[check];
  return (
    <li className="col-span-full grid grid-cols-subgrid items-baseline">
      <span className={`text-center ${toneText[tone]}`}>
        {glyph && <Glyph char={glyph} />}
      </span>
      <span className={`wrap-anywhere ${check === "later" ? "text-mut" : ""}`}>
        {name}
        <span className="sr-only"> {label}:</span>
      </span>
      <span className="min-w-0 wrap-anywhere @max-[560px]:col-start-2">
        {children}
      </span>
      {action && (
        <span className="text-right @max-[560px]:col-start-2 @max-[560px]:text-left">
          {action}
        </span>
      )}
    </li>
  );
}

/** One of Dock's reasons as a sentence, its `commands` in the code font. */
const Sentence = ({ children }: { children: string }) => (
  <>
    {children.split("`").map((part, i) =>
      i % 2 ? (
        <span key={part} className="font-mono">
          {part}
        </span>
      ) : (
        part
      ),
    )}
    {!/[.!?]$/.test(children) && "."}
  </>
);

function Value({
  type,
  text,
  label,
}: {
  type?: string;
  text: string;
  label?: string;
}) {
  return (
    <span className="inline-flex flex-wrap items-baseline gap-x-1.5">
      <span className="font-mono wrap-anywhere">
        {type && `${type} `}
        {text}
      </span>
      <CopyButton text={text} label={label} />
    </span>
  );
}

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
