import type { components } from "../../../web/src/api/schema";

export type { paths } from "../../../web/src/api/schema";

type Schemas = components["schemas"];

/** Types of the daemon API, generated into web/ from web/openapi.json. */
export type Alert = Schemas["Alert"];
export type AuditEvent = Schemas["AuditEvent"];
export type ProjectOverview = Schemas["ProjectOverview"];
export type ServiceOverview = Schemas["ServiceOverview"];
export type QueueItem = Schemas["QueueItem"];
export type Me = Schemas["Me"];
export type Problem = Schemas["Error"];
export type Org = Schemas["Org"];
export type Release = Schemas["Release"];
export type AccessRequest = Schemas["AccessRequest"];
export type AccessRequestCheck = Schemas["AccessRequestCheck"];
