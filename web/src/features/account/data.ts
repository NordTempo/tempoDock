import { queryOptions } from "@tanstack/react-query";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";

// What the account page reads: the caller's second factors (ADR 0057),
// which the step-up dialog reads too, and their mail settings. What it
// changes is in ./actions, which only the page itself loads.

export type TwoFactor = components["schemas"]["TwoFactor"];
export type Factor = components["schemas"]["Factor"];
export type TOTPSetup = components["schemas"]["TOTPSetup"];

export const twoFactorKey = ["two-factor"];

/** The caller's second factors and unused recovery codes (`dock me two-factor`). */
export const twoFactorQuery = () =>
  queryOptions({
    queryKey: twoFactorKey,
    queryFn: async () => {
      const tf = await body(api.GET("/api/v1/me/two-factor"));
      return { ...tf, factors: tf.factors ?? [] };
    },
  });

export const myEmailKey = ["me", "email"];

/** The mail the caller may turn off (`dock me email`, ADR 0079). */
export const myEmailQuery = () =>
  queryOptions({
    queryKey: myEmailKey,
    queryFn: () => body(api.GET("/api/v1/me/email")),
  });
