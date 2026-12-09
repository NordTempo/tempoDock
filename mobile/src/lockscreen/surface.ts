import type { DeployCard } from "./deploy.ts";
import type { InboxSummary } from "./summary.ts";

/**
 * The lock screen pieces each platform draws (widgets.tsx for iPhone and
 * the web build, widgets.android.tsx for Android), behind one shape so
 * the app never branches on the platform.
 */
export type Surfaces = {
  /** Shows a summary in both home screen widgets. */
  showSummary(summary: InboxSummary): void;
  /** Shows a newly watched deploy's card, replacing any other. */
  startDeploy(card: DeployCard): Promise<void>;
  /** Updates the card; false when it is gone because the person dismissed it. */
  updateDeploy(card: DeployCard): Promise<boolean>;
  /** Ends the card with its last content; it stays a while, then goes. */
  endDeploy(card: DeployCard): Promise<void>;
  /** Removes any card at once, as signing out does. */
  clearDeploy(): Promise<void>;
};
