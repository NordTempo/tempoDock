import { api, body, done } from "../../api/client";
import { serviceWide, useAction } from "../../data/mutations";
import { keys, servicePath } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { toName } from "./paths";

/**
 * Sends a path of a domain to a service, or changes one that does.
 * `domainProject` is the project the domain is in.
 */
export const useSetPath = () =>
  useAction(
    ({
      ref,
      domainProject: _,
      ...path
    }: {
      ref: ServiceRef;
      domainProject: string;
      hostname: string;
      path: string;
      strip_prefix: boolean;
      move: boolean;
    }) =>
      body(
        api.PUT(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/paths",
          { params: { path: servicePath(ref) }, body: path },
        ),
      ),
    ({ ref, domainProject }) => [
      ...serviceWide(ref),
      keys.overview(domainProject),
    ],
    (_, { path: p }) =>
      `${p.hostname}${p.path} goes to ${toName(p)}${p.running ? "" : `, which isn't running yet`}`,
  );

/** Ends a path; ref is the service it goes to, or the domain's own. */
export const useRemovePath = () =>
  useAction(
    ({ ref, ...query }: { ref: ServiceRef; hostname: string; path: string }) =>
      done(
        api.DELETE(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/paths",
          { params: { path: servicePath(ref), query } },
        ),
      ),
    ({ ref }) => serviceWide(ref),
    ({ hostname, path }) => `Removed ${hostname}${path}`,
  );
