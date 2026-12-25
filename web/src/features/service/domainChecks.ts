import type {
  AddressUse,
  Domain,
  ServiceRef,
  ServiceView,
} from "../../data/types";
import { homeOnly, type State } from "../../ui/status.ts";

/** Where one line of a domain's checklist is. */
export type Check = "done" | "running" | "todo" | "failed" | "later";

/** Each check's mark, with the word a screen reader says for it. */
export const checkStates: Record<Check, State> = {
  done: { tone: "ok", glyph: "●", label: "done" },
  running: { tone: "prog", glyph: "◐", label: "in progress" },
  todo: { tone: "warn", glyph: "▲", label: "to do" },
  failed: { tone: "fail", glyph: "✕", label: "failed" },
  later: { tone: "mut", glyph: "○", label: "later" },
};

/**
 * What a domain needs before it serves: its TXT record (absent once the
 * name is proved), DNS, and its certificate (absent where Dock needs none:
 * plain HTTP, or Cloudflare's own at the tunnel).
 */
export function domainChecks(d: Domain): {
  proof?: Check;
  dns: Check;
  certificate?: Check;
} {
  const failed = d.status === "error";
  const proof = d.verification && (failed ? "failed" : "todo");
  const dns = proof ? "todo" : dnsCheck(d);
  const none =
    d.url.startsWith("http:") ||
    d.dns?.provider === "cloudflare" ||
    d.dns_records?.some((r) => r.value.endsWith(".cfargotunnel.com"));
  return { proof, dns, certificate: none ? undefined : certificate() };

  function certificate(): Check {
    if (d.certificate || d.status === "active") return "done";
    if (dns !== "done") return "later";
    if (failed && d.private) return "todo";
    return failed ? "failed" : "running";
  }
}

function dnsCheck(d: Domain): Check {
  if (homeOnly(d)) return "done";
  if (d.dns?.status === "error") return "failed";
  if (d.dns?.status === "pending" || d.dns?.status === "deleting")
    return "running";
  switch (d.status) {
    case "added":
      return "running";
    case "waiting_for_dns":
      return d.dns ? "running" : "todo";
    case "error":
      return d.dns?.provider === "cloudflare" || strays(d) ? "failed" : "done";
    default:
      return "done";
  }
}

const strays = (d: Domain) => {
  const right = (d.dns_records ?? [])
    .filter((r) => r.type === "A" || r.type === "AAAA")
    .map((r) => r.value);
  return (
    right.length > 0 && !!d.resolved_ips?.some((ip) => !right.includes(ip))
  );
};

/** The variables of one service that run with an old address of `of`. */
export type OldAddress = {
  service: string;
  of: string;
  variables: string[];
  /** What they still have, where Dock knows it. */
  running?: string;
  /** What a redeploy gives them; without one it fails. */
  address?: string;
};

/**
 * What still runs with an old address: that of `service` in every service
 * of its environment, or with `by`, that of any service in this one. One
 * entry per service and address; none while the service deploys.
 */
export function oldAddresses(
  services: readonly ServiceView[],
  service: string,
  by = false,
): OldAddress[] {
  const found: OldAddress[] = [];
  for (const s of services) {
    if (s.deploying || (by && s.service.name !== service)) continue;
    for (const use of s.address_uses ?? []) {
      if (!use.stale || (!by && use.of !== service)) continue;
      const same = found.find(
        (o) => o.service === use.service && o.of === use.of,
      );
      if (!same) {
        const { of, running, address } = use;
        found.push({
          service: use.service,
          of,
          variables: [use.variable],
          running,
          address,
        });
      } else {
        same.variables.push(use.variable);
        if (same.running !== use.running) same.running = undefined;
      }
    }
  }
  return found;
}

/**
 * The services whose variables get a domain's hostname: those that run
 * with it `now`, those that will with their `next` deploy (or the one
 * under way), and for one of your own that doesn't work yet, those that
 * can `later`, once it does and takes over from a generated one.
 */
export function addressUsers(
  services: readonly ServiceView[],
  { service }: Pick<ServiceRef, "service">,
  d: Domain,
) {
  const domains =
    services.find((s) => s.service.name === service)?.domains ?? [];
  const uses = services
    .flatMap((s) => s.address_uses ?? [])
    .filter((u) => u.of === service);
  const takesOver = (u: AddressUse) => {
    const now = domains.find((x) => x.hostname === u.address);
    return (
      d.status !== "active" &&
      !d.redirect_to &&
      !d.generated &&
      !d.hostname.startsWith("*.") &&
      !!now &&
      now.hostname !== d.hostname &&
      (now.generated || now.hostname.startsWith("*."))
    );
  };
  const names = (of: AddressUse[]) => [...new Set(of.map((u) => u.service))];
  const its = uses.filter((u) => u.address === d.hostname && !u.stale);
  return {
    now: names(its.filter((u) => u.current)),
    next: names(its.filter((u) => !u.current)),
    later: names(uses.filter(takesOver)),
  };
}
