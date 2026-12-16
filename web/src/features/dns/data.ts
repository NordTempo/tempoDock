import {
  queryOptions,
  useQuery,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { api, body, done, list } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { keys } from "../../data/queries";
import type { CloudflareScope } from "../cloudflare/data";

// DNS connections besides Cloudflare: credentials Dock adds A/AAAA records
// and wildcard certificate records with. The platform's live on the
// console's DNS page, an org's own in its settings, next to Cloudflare's.

type Schemas = components["schemas"];
export type DNSConnection = Schemas["DNSConnection"];
export type DNSProvider = DNSConnection["provider"];
export type DNSCredentials = Schemas["DNSCredentials"];

const scopeQuery = (scope: CloudflareScope) =>
  scope === "platform" ? { platform: true } : {};

export const dnsKey = ["dns"] as const;

export const dnsQuery = (scope: CloudflareScope = "platform") =>
  queryOptions({
    queryKey: [...dnsKey, scope],
    queryFn: () =>
      list(api.GET("/api/v1/dns", { params: { query: scopeQuery(scope) } })),
  });

export const useDNS = (scope: CloudflareScope) =>
  useSuspenseQuery(dnsQuery(scope)).data;

/** Every zone domains can be added from, Cloudflare's included. */
export const useDNSZones = () =>
  useQuery({
    queryKey: [...dnsKey, "zones"],
    queryFn: () => list(api.GET("/api/v1/dns/zones")),
  });

/** What each provider is called and signs in with, in the CLI's order. */
export const providers: Record<
  DNSProvider,
  { title: string; fields: (keyof DNSCredentials)[]; hint: string }
> = {
  hetzner: {
    title: "Hetzner",
    fields: ["token"],
    hint: "An API token with Read & Write on the project that holds the zones.",
  },
  route53: {
    title: "Route 53",
    fields: ["key_id", "secret"],
    hint: "An access key allowed route53:ListHostedZones, ListResourceRecordSets and ChangeResourceRecordSets.",
  },
  digitalocean: {
    title: "DigitalOcean",
    fields: ["token"],
    hint: "A personal access token with read and write on domains.",
  },
  ovh: {
    title: "OVH",
    fields: ["key_id", "secret", "consumer_key"],
    hint: "Keys allowed GET /domain/zone/*, POST and DELETE /domain/zone/*/record* and POST /domain/zone/*/refresh.",
  },
  porkbun: {
    title: "Porkbun",
    fields: ["key_id", "secret"],
    hint: "API keys, with API access turned on for each domain.",
  },
};

/** A credential field's label for a provider. */
export function fieldLabel(p: DNSProvider, f: keyof DNSCredentials): string {
  switch (f) {
    case "token":
      return "API token";
    case "key_id":
      return p === "route53"
        ? "Access key ID"
        : p === "ovh"
          ? "Application key"
          : "API key";
    case "secret":
      return p === "route53"
        ? "Secret access key"
        : p === "ovh"
          ? "Application secret"
          : "Secret API key";
    case "consumer_key":
      return "Consumer key";
    case "endpoint":
      return "Endpoint";
  }
}

const useDNSAction = <Vars, Data>(mutationFn: (vars: Vars) => Promise<Data>) =>
  useAction(mutationFn, () => [dnsKey, keys.servers, ["audit"]]);

export const useAddDNS = (scope: CloudflareScope) =>
  useDNSAction((input: Schemas["CreateDNSConnectionRequest"]) =>
    body(
      api.POST("/api/v1/dns", {
        params: { query: scopeQuery(scope) },
        body: input,
      }),
    ),
  );

export const useUpdateDNS = (scope: CloudflareScope) =>
  useDNSAction(
    ({
      name,
      change,
    }: {
      name: string;
      change: Schemas["UpdateDNSConnectionRequest"];
    }) =>
      body(
        api.PATCH("/api/v1/dns/{dns}", {
          params: { path: { dns: name }, query: scopeQuery(scope) },
          body: change,
        }),
      ),
  );

export const useRefreshDNS = (scope: CloudflareScope) =>
  useDNSAction((name: string) =>
    body(
      api.POST("/api/v1/dns/{dns}/refresh", {
        params: { path: { dns: name }, query: scopeQuery(scope) },
      }),
    ),
  );

export const useRemoveDNS = (scope: CloudflareScope) =>
  useDNSAction((name: string) =>
    done(
      api.DELETE("/api/v1/dns/{dns}", {
        params: { path: { dns: name }, query: scopeQuery(scope) },
      }),
    ),
  );

/** Tries every failed DNS record and wildcard certificate again. */
export const useRetryDNS = () =>
  useDNSAction(() => body(api.POST("/api/v1/dns/retry")));
