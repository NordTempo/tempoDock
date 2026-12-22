import type { ServiceRef } from "../../data/types";
import type { Site, SiteSettings } from "./data";

/** The script a counted hostname's pages load. */
export const scriptTag = '<script src="/_dock/a/s.js" defer></script>';

/** Whether Dock adds the script to the site's pages (ADR 0106): never for
 * consent none, whose pages load it once the visitor agrees. */
export const addsScript = (s: SiteSettings) =>
  !!s.auto_script && s.consent !== "none";

/** The service's live site, as a list (at most one, ADR 0104). */
export const sitesOf = (all: Site[], ref: ServiceRef) =>
  all.filter(
    (s) =>
      !s.archived &&
      s.environment === ref.environment &&
      s.service === ref.service,
  );
