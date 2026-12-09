import type { Surfaces } from "./surface.ts";

/** The web build has no lock screen: every piece is a no-op. */
export const surfaces: Surfaces = {
  showSummary() {},
  startDeploy: async () => {},
  updateDeploy: async () => false,
  endDeploy: async () => {},
  clearDeploy: async () => {},
};
