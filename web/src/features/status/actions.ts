import { api, body, done } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import {
  type IncidentState,
  type OutsideCheck,
  type StatusComponentInput,
  statusKeys,
  toIncident,
  toOutside,
  toPage,
} from "./data";

// What the status page editors change (ADR 0073); only they load it.

type Schema = components["schemas"];

export const useAddOutsideCheck = () =>
  useAction(
    (req: Schema["AddUptimeCheckRequest"]) =>
      body(api.POST("/api/v1/outside-uptime-checks", { body: req })).then(
        toOutside,
      ),
    () => [statusKeys.outside],
    (_, c) => `Checking ${c.url}`,
  );

export const useUpdateOutsideCheck = () =>
  useAction(
    ({ id, ...req }: Schema["UpdateUptimeCheckRequest"] & { id: number }) =>
      body(
        api.PATCH("/api/v1/outside-uptime-checks/{id}", {
          params: { path: { id } },
          body: req,
        }),
      ).then(toOutside),
    () => [statusKeys.outside],
    (_, c) => `Saved the check of ${c.url}`,
  );

/** Removing a check takes it out of the components that show it. */
export const useRemoveOutsideCheck = () =>
  useAction(
    (c: OutsideCheck) =>
      done(
        api.DELETE("/api/v1/outside-uptime-checks/{id}", {
          params: { path: { id: c.id } },
        }),
      ),
    () => [statusKeys.all],
    (c) => `Removed the check of ${c.url}`,
  );

export const useCreateStatusPage = () =>
  useAction(
    (req: Schema["CreateStatusPageRequest"]) =>
      body(api.POST("/api/v1/status-pages", { body: req })).then(toPage),
    () => [statusKeys.all],
    (_, p) => `Made status page ${p.slug}`,
  );

export const useUpdateStatusPage = (slug: string) =>
  useAction(
    (patch: Schema["UpdateStatusPageRequest"]) =>
      body(
        api.PATCH("/api/v1/status-pages/{page}", {
          params: { path: { page: slug } },
          body: patch,
        }),
      ).then(toPage),
    () => [statusKeys.all],
    (patch) =>
      patch.slug
        ? `Renamed ${slug} to ${patch.slug}`
        : patch.published === true
          ? `Published ${slug}`
          : patch.published === false
            ? `Unpublished ${slug}`
            : `Saved ${slug}`,
  );

export const useCheckStatusHostname = (slug: string) =>
  useAction(
    () =>
      body(
        api.POST("/api/v1/status-pages/{page}/hostname/check", {
          params: { path: { page: slug } },
        }),
      ).then(toPage),
    () => [statusKeys.all],
    (_, p) =>
      p.hostname?.verified
        ? `${p.hostname.hostname} is verified`
        : "The TXT record isn't there yet",
  );

export const useDeleteStatusPage = (slug: string) =>
  useAction(
    () =>
      done(
        api.DELETE("/api/v1/status-pages/{page}", {
          params: { path: { page: slug } },
        }),
      ),
    () => [statusKeys.list],
    () => `Removed status page ${slug}`,
  );

export const useSetStatusComponents = (slug: string) =>
  useAction(
    (components: StatusComponentInput[]) =>
      body(
        api.PUT("/api/v1/status-pages/{page}/components", {
          params: { path: { page: slug } },
          body: { components },
        }),
      ).then(toPage),
    () => [statusKeys.all],
  );

export const useOpenIncident = (slug: string) =>
  useAction(
    (req: Schema["OpenIncidentRequest"]) =>
      body(
        api.POST("/api/v1/status-pages/{page}/incidents", {
          params: { path: { page: slug } },
          body: req,
        }),
      ).then(toIncident),
    () => [statusKeys.all],
    (_, i) =>
      i.state === "draft" ? `Saved draft ${i.title}` : `Opened ${i.title}`,
  );

const postedText: Partial<Record<IncidentState, string>> = {
  resolved: "Resolved",
  in_progress: "Started",
  completed: "Completed",
  cancelled: "Cancelled",
};

export const useScheduleMaintenance = (slug: string) =>
  useAction(
    (req: Schema["ScheduleMaintenanceRequest"]) =>
      body(
        api.POST("/api/v1/status-pages/{page}/maintenance", {
          params: { path: { page: slug } },
          body: req,
        }),
      ).then(toIncident),
    () => [statusKeys.all],
    (_, w) => `Scheduled ${w.title}`,
  );

export const usePostIncidentUpdate = (id: string) =>
  useAction(
    (req: Schema["PostIncidentUpdateRequest"]) =>
      body(
        api.POST("/api/v1/incidents/{incident}/updates", {
          params: { path: { incident: id } },
          body: req,
        }),
      ).then(toIncident),
    () => [statusKeys.all],
    (req) => postedText[req.state] ?? "Posted update",
  );

export const useUpdateIncident = (id: string) =>
  useAction(
    (req: Schema["UpdateIncidentRequest"]) =>
      body(
        api.PATCH("/api/v1/incidents/{incident}", {
          params: { path: { incident: id } },
          body: req,
        }),
      ).then(toIncident),
    () => [statusKeys.all],
  );

export const useEditIncidentUpdate = (id: string) =>
  useAction(
    ({ update, message }: { update: number; message: string }) =>
      body(
        api.PATCH("/api/v1/incidents/{incident}/updates/{update}", {
          params: { path: { incident: id, update } },
          body: { message },
        }),
      ).then(toIncident),
    () => [statusKeys.all],
    () => "Edited update",
  );

export const useDeleteIncident = (id: string) =>
  useAction(
    () =>
      done(
        api.DELETE("/api/v1/incidents/{incident}", {
          params: { path: { incident: id } },
        }),
      ),
    () => [statusKeys.all],
    () => `Removed incident ${id}`,
  );

export const useAddStatusHook = (slug: string) =>
  useAction(
    (req: Schema["AddStatusHookRequest"]) =>
      body(
        api.POST("/api/v1/status-pages/{page}/hooks", {
          params: { path: { page: slug } },
          body: req,
        }),
      ),
    () => [statusKeys.hooks(slug)],
    (req) => `Added hook ${req.name}`,
  );

export const useRemoveStatusHook = (slug: string) =>
  useAction(
    (name: string) =>
      done(
        api.DELETE("/api/v1/status-pages/{page}/hooks/{hook}", {
          params: { path: { page: slug, hook: name } },
        }),
      ),
    () => [statusKeys.hooks(slug)],
    (name) => `Removed hook ${name}`,
  );

export const useTestStatusHook = (slug: string) =>
  useAction(
    (name: string) =>
      body(
        api.POST("/api/v1/status-pages/{page}/hooks/{hook}/test", {
          params: { path: { page: slug, hook: name } },
        }),
      ),
    () => [statusKeys.hooks(slug)],
    (name, res) =>
      res.ok
        ? `Posted a test update to ${name}`
        : `${name} failed: ${res.error}`,
  );
