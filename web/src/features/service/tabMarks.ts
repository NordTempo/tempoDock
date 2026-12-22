import { useQuery } from "@tanstack/react-query";
import { domainNeedsAttention } from "../../data/problems";
import { queries } from "../../data/queries";
import type { ServiceRef, ServiceView } from "../../data/types";

/**
 * What a service's tabs and menu rows say beside their names: `staged`
 * where changes wait to be applied, and what needs a look, a word and a
 * sentence each (`domain`, `uptime`; undefined while fine). Changes that
 * didn't load mark nothing.
 */
export function useTabMarks(ref: ServiceRef, view: ServiceView) {
  const { data: changes } = useQuery(queries.changes(ref));
  const mine = (c: { service?: string }) =>
    !c.service || c.service === ref.service;
  return {
    staged: {
      Variables: changes?.variables.some(mine),
      Settings:
        changes?.settings.some(mine) ||
        changes?.volumes.some((v) => v.service === ref.service) ||
        changes?.domains.some((d) => d.service === ref.service),
    } as Partial<Record<string, boolean>>,
    domain: view.domains.some(domainNeedsAttention)
      ? {
          word: "domain",
          says: "a domain needs attention: waiting for DNS or failing",
        }
      : undefined,
    uptime:
      view.uptime?.state === "down"
        ? { word: "down", says: "an uptime check is down" }
        : undefined,
  };
}
