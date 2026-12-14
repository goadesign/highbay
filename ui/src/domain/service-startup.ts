// The waiting review displayed in Build and in the project attention tray.
import type { ServiceStartupStatus } from "../types";

export function startupNeedsReview(startup: ServiceStartupStatus | undefined): boolean {
  return startup?.progress.state === "first_review" || startup?.progress.state === "update_review";
}
