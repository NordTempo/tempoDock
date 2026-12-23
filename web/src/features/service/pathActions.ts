import { api, body, done } from "../../api/client";
import { serviceWide, useAction } from "../../data/mutations";
import { servicePath } from "../../data/queries";
import type { ServiceRef } from "../../data/types";

/** Sends a path of a domain to a service, or changes one that does. */
export const useSetPath = () =>
  useAction(
    ({
      ref,
      ...path
    }: {
      ref: ServiceRef;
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
    ({ ref }) => serviceWide(ref),
    (_, { path: p }) =>
      `${p.hostname}${p.path} goes to ${p.service}${p.running ? "" : `, which isn't running yet`}`,
  );

/** Ends a path; ref is the service it goes to. */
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
