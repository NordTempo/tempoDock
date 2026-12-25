import { Link } from "@tanstack/react-router";
import { domainNeedsAttention } from "../../data/problems";
import type { Domain, ServiceRef, ServiceView } from "../../data/types";
import { useOrg } from "../../shell/location";
import { homeOnly } from "../../ui/status";
import { movedTag, UpdateImage } from "../images/UpdateImage";
import { VulnRow } from "../images/VulnRow";
import { FailingRelease, useFailingRelease } from "../monitor/FailingRelease";
import { AttentionRow as Row } from "./AttentionRow";
import { oldAddresses } from "./domainChecks";
import { OldAddressWords, Redeploy } from "./OldAddress";

/**
 * What needs a look on a service, said once (ADR 0076): under the
 * Overview's status, one list instead of stacked bands. A row each for
 * a release that made requests fail, critical or high vulnerabilities in
 * the live image, a template database whose image tag has a newer image
 * (with vulnerabilities, Update sits in their row), a down uptime check,
 * an old address it still runs with and a domain that needs attention,
 * each with its way to act (a failed deploy has its own block above,
 * FailedDeploy). Elsewhere these are a dot, a chip or a count.
 * Nothing renders while nothing needs a look.
 */
export function NeedsAttention({
  serviceRef: ref,
  view,
}: {
  serviceRef: ServiceRef;
  view: ServiceView;
}) {
  const org = useOrg();
  const scan = view.scan;
  const vulnerable =
    scan?.state === "scanned" && (scan.critical > 0 || scan.high > 0);
  const moved = movedTag(scan, view);
  const update = !vulnerable && view.service.template ? moved : undefined;
  const down = view.uptime?.state === "down";
  const old = oldAddresses([view], ref.service, true);
  const domains = view.domains.filter(domainNeedsAttention);
  const failing = useFailingRelease(ref);
  if (
    !failing &&
    !vulnerable &&
    !update &&
    !down &&
    !old.length &&
    !domains.length
  )
    return null;
  return (
    <section
      aria-label="Needs attention"
      className="border-t border-line [&>*:last-child]:border-b-0"
    >
      {failing && <FailingRelease serviceRef={ref} failing={failing} />}
      {vulnerable && scan && (
        <VulnRow serviceRef={ref} view={view} scan={scan} />
      )}
      {update && (
        <Row
          tone="warn"
          action={<UpdateImage serviceRef={ref} view={view} base={update} />}
        >
          <span className="font-mono">{update.image}</span> has a newer image
        </Row>
      )}
      {down && (
        <Row
          tone="fail"
          action={
            <Link
              to="/$org/$project/$environment/$service/settings"
              params={{ org, ...ref }}
              hash="health"
              className="btn sm"
            >
              Uptime checks
            </Link>
          }
        >
          <span className="text-fail">An uptime check is down</span>
        </Row>
      )}
      {old.map((o) => (
        <Row
          key={o.of}
          tone="warn"
          action={
            o.address ? (
              <Redeploy serviceRef={ref} stateful={!!view.service.stateful} />
            ) : (
              <Link
                to="/$org/$project/$environment/$service/settings"
                params={{ org, ...ref, service: o.of }}
                hash="domains"
                className="btn sm"
              >
                Add a domain
              </Link>
            )
          }
        >
          {ref.service} <OldAddressWords start="still" old={o} />
        </Row>
      ))}
      {domains[0] && (
        <Row
          tone="warn"
          action={
            <Link
              to="/$org/$project/$environment/$service/settings"
              params={{ org, ...ref }}
              hash="domains"
              className="btn sm"
            >
              {domains[0].status === "waiting_for_dns"
                ? "Set up DNS"
                : domains.length > 1
                  ? "Fix domains"
                  : "Fix domain"}
            </Link>
          }
        >
          <span className="font-mono">{domains[0].hostname}</span>{" "}
          {domainProblem(domains[0])}
          {domains.length > 1 && (
            <span className="text-mut">
              {" "}
              · {domains.length - 1} more{" "}
              {domains.length > 2 ? "domains need" : "domain needs"} attention
            </span>
          )}
        </Row>
      )}
    </section>
  );
}

function domainProblem(d: Domain) {
  if (d.dns?.status === "error") {
    return (
      <span className="text-warn">Cloudflare: {d.dns.reason ?? "error"}</span>
    );
  }
  if (homeOnly(d)) {
    return (
      <>
        needs a certificate
        <span className="text-mut"> · only your network can open it</span>
      </>
    );
  }
  if (d.status === "error") {
    return (
      <span className="text-warn">{d.status_reason ?? "has an error"}</span>
    );
  }
  if (d.private) {
    return (
      <>
        points at{" "}
        <span className="font-mono">{d.resolved_ips?.join(", ")}</span>, where
        this server doesn't answer
      </>
    );
  }
  const record = d.dns_records?.[0];
  return (
    <>
      is waiting for DNS
      {record && (
        <span className="text-mut">
          {" "}
          · needs{" "}
          <span className="font-mono">
            {record.type} {record.value}
          </span>
        </span>
      )}
    </>
  );
}
