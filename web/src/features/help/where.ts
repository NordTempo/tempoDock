import type { FileRouteTypes } from "../../routeTree.gen";
import type { TopicId } from "./topics";

type RouteId = FileRouteTypes["id"];

type Prefixes<S extends string> = S extends `${infer Head}/${infer Rest}`
  ? Head | `${Head}/${Prefixes<Rest>}`
  : S;

const helpAt = {
  "/_app/$org": "start",
  "/_app/$org/$project/compare": "deploying",
  "/_app/$org/$project/settings": "services",
  "/_app/$org/$project/$environment/$service": "services",
  "/_app/$org/$project/$environment/$service/monitor": "logs",
  "/_app/$org/$project/$environment/$service/monitor/requests": "requests",
  "/_app/$org/$project/$environment/$service/monitor/traces": "requests",
  "/_app/$org/$project/$environment/$service/monitor/errors": "errors",
  "/_app/$org/$project/$environment/$service/monitor/resources": "metrics",
  "/_app/$org/$project/$environment/$service/jobs": "jobs",
  "/_app/$org/$project/$environment/$service/shell": "jobs",
  "/_app/$org/$project/$environment/$service/data": "data",
  "/_app/$org/$project/$environment/$service/variables": "variables",
  "/_app/$org/$project/$environment/$service/settings": "services",
  "/_app/$org/$project/$environment/$service/history": "deploying",
  "/_app/$org/$project/$environment/$service_/releases": "deploying",
  "/_app/$org/errors": "errors",
  "/_app/$org/errors_": "errors",
  "/_app/$org/requests": "requests",
  "/_app/$org/analytics": "analytics",
  "/_app/$org/images": "images",
  "/_app/$org/status": "status-pages",
  "/_app/$org/inbox": "alerts",
  "/_app/$org/alerts": "alerts",
  "/_app/$org/activity": "organizations",
  "/_app/$org/audit": "organizations",
  "/_app/$org/settings": "organizations",
  "/_app/$org/settings/archived": "organizations",
  "/_app/$org/settings/alerts": "alerts",
  "/_app/$org/settings/members": "access",
  "/_app/$org/settings/groups": "access",
  "/_app/$org/settings/roles": "access",
  "/_app/$org/settings/agents": "agents",
  "/_app/$org/settings/tokens": "access",
  "/_app/$org/settings/data-access": "data",
  "/_app/$org/settings/variables": "variables",
  "/_app/$org/settings/analytics": "analytics",
  "/_app/$org/settings/dns": "domains",
  "/_app/account": "access",
  "/_app/console": "servers",
  "/_app/console/builders": "builders",
  "/_app/console/builders_/$server": "builders",
  "/_app/console/email": "access",
} as const satisfies Partial<Record<Prefixes<RouteId>, TopicId>>;

const entries: Partial<Record<string, TopicId>> = helpAt;

/** The topic for the page whose deepest matched route is `routeId`. */
export function topicAt(routeId: string): TopicId {
  let id = routeId.replace(/\/$/, "");
  while (id) {
    const topic = entries[id];
    if (topic) return topic;
    id = id.slice(0, id.lastIndexOf("/"));
  }
  return "start";
}
