import { api, body } from "../../api/client";
import { serviceWide, useAction } from "../../data/mutations";
import { servicePath } from "../../data/queries";
import type { ServiceRef } from "../../data/types";

// Stopping and starting a service (ADR 0050), for the service header's
// actions. Live events patch the status as it changes; the audit event
// refetches the overview, which carries stopped_at and stopped_by.

/** Stops the service: its domains answer 503 and its container is removed. */
export const useStopService = () =>
  useAction(
    (ref: ServiceRef) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/stop",
          { params: { path: servicePath(ref) } },
        ),
      ),
    serviceWide,
    (ref) => `Stopped ${ref.service}`,
  );

/** Starts a stopped service: a copy of its active release, health checked. */
export const useStartService = () =>
  useAction(
    (ref: ServiceRef) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/start",
          { params: { path: servicePath(ref) } },
        ),
      ),
    serviceWide,
    (ref) => `Starting ${ref.service}`,
  );

/**
 * Restarts the service: a new release with the active one's image and
 * config. No notice here: the header follows the release and says once,
 * in one notice, when it serves or fails.
 */
export const useRestartService = () =>
  useAction(
    ({ ref }: { ref: ServiceRef }) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/restart",
          { params: { path: servicePath(ref) } },
        ),
      ),
    ({ ref }) => serviceWide(ref),
  );

/**
 * Deploys the running image again with the service's current variables
 * and domains, without a build.
 */
export const useRedeploy = () =>
  useAction(
    (ref: ServiceRef) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/redeploy",
          { params: { path: servicePath(ref) } },
        ),
      ),
    serviceWide,
    (ref, r) => [`Redeploying ${ref.service} as r${r.number}`, "info"],
  );

/**
 * Cancels a release that is deploying (ADR 0086). The answer comes once
 * it is canceled; the release's own event patches the page.
 */
export const useCancelRelease = () =>
  useAction(
    ({ ref, number }: { ref: ServiceRef; number: number }) =>
      body(
        api.POST(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/releases/{number}/cancel",
          { params: { path: { ...servicePath(ref), number } } },
        ),
      ),
    ({ ref }) => serviceWide(ref),
    ({ number }) => `Canceled r${number}`,
  );

/**
 * Cancels any org's deploy from the console's queue, by release ID
 * (operators). The queue's events move it out; the release's own page
 * is the org's.
 */
export const useConsoleCancelRelease = () =>
  useAction(
    ({ id }: { id: number; number: number }) =>
      body(
        api.POST("/api/v1/console/releases/{id}/cancel", {
          params: { path: { id } },
        }),
      ),
    () => [["deploy-queue"]],
    ({ number }) => `Canceled r${number}`,
  );
