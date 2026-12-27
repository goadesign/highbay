// Resume and Not now keep their save outcomes while Workspace catches up.
import React, { useEffect, useRef } from "react";
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import { replyUnconfirmed, type Outcome } from "./transport";
import type { BrowserSession, ChangeRevision, WorkspaceOverview } from "./types";
import { Button, useFocusOnRemoval } from "./ui";
import { requestPlace } from "./workspace-build-agreements";
import type { ProposalArrival, WorkspaceRequest } from "./workspace-route";

type Placement = "restore_set_aside_change" | "defer_proposal";
type PlacementOutcome = { kind: "saved" } | { kind: "unconfirmed" } | { kind: "refused"; message: string };

// PlacementNotice tells the person what is known about one submitted action.
export interface PlacementNotice {
  operation: Placement;
  message: string;
  dismiss: () => void;
}

interface PlacementAttempt {
  revision: ChangeRevision;
  session: BrowserSession;
  visit: number;
  progress: PlacementOutcome | { kind: "sending" };
  follow?: () => boolean;
}

interface PlacementHost {
  request: WorkspaceRequest;
  refresh(): Promise<boolean>;
  session(): BrowserSession | null;
  visit(): number;
  address(): WorkspaceAddress;
  followDeferred(next: WorkspaceAddress, arrival: ProposalArrival): void;
  render(): void;
}

// createPlacementActions lets a save finish independently of the view read.
export function createPlacementActions(host: PlacementHost) {
  const attempts = new Map<Placement, PlacementAttempt>();

  async function submit(operation: Placement, revision: ChangeRevision, follow?: () => boolean) {
    const session = host.session();
    const pending = attempts.get(operation);
    if (session === null || pending?.session === session && pending.progress.kind === "sending") return;
    const visit = host.visit();
    const attempt: PlacementAttempt = { revision, session, visit, progress: { kind: "sending" }, follow };
    attempts.set(operation, attempt);
    host.render();
    try {
      const result = await host.request(operation, revision);
      if (host.session() !== session || attempts.get(operation) !== attempt) return;
      const outcome = placementOutcome(result);
      attempt.progress = outcome;
      if (result.ok && visit === host.visit() && follow?.()) return;
      if (outcome.kind !== "refused" || !result.ok && result.status === 409) await host.refresh();
    } finally {
      host.render();
    }
  }

  // observe retires a notice only when the fresh Workspace shows the exact
  // request in the destination. An explicit refusal stays a refusal.
  function observe(workspace: WorkspaceOverview) {
    for (const [operation, attempt] of attempts) {
      const { session, visit, progress, revision, follow } = attempt;
      if (session !== host.session() || progress.kind === "refused" || progress.kind === "sending") continue;
      if (!placementVisible(operation, revision, workspace)) continue;
      attempts.delete(operation);
      if (progress.kind === "unconfirmed" && follow !== undefined && visit === host.visit()) {
        queueMicrotask(() => { if (session === host.session() && visit === host.visit()) follow(); });
      }
    }
  }

  function notices(): PlacementNotice[] {
    return [...attempts].flatMap(([operation, attempt]) => {
      const { progress, session, visit } = attempt;
      if (session !== host.session() || progress.kind === "sending") return [];
      let message: string;
      if (progress.kind === "saved") {
        message = operation === "defer_proposal" ? "Highbay kept the proposal for later." : "Highbay resumed the agreement.";
      } else if (progress.kind === "unconfirmed") {
        message = operation === "defer_proposal"
          ? "Highbay couldn’t confirm whether it kept the proposal for later."
          : "Highbay couldn’t confirm whether it resumed the agreement.";
      } else {
        if (visit !== host.visit()) return [];
        message = progress.message;
      }
      return [{ operation, message, dismiss: () => {
        if (attempts.get(operation) !== attempt) return;
        attempts.delete(operation);
        host.render();
      } }];
    });
  }

  function defer(revision: ChangeRevision, next: WorkspaceAddress, from?: DOMRect) {
    const before = host.address();
    return submit("defer_proposal", revision, () => {
      if (host.address() !== before) return false;
      host.followDeferred(next, { kind: "deferred", changeID: revision.change_id, revision: revision.request_revision, from });
      return true;
    });
  }

  return {
    restore: (agreement: ChangeRevision) => submit("restore_set_aside_change", agreement),
    defer, observe, notices,
    deferring: () => attempts.get("defer_proposal")?.progress.kind === "sending",
    resetSession: () => attempts.clear(),
  };
}

// PlacementNotices keeps each outcome visible until it is dismissed or the
// workspace shows the action's result. If a focused notice disappears, focus
// returns to the current view.
export function PlacementNotices({ notices }: { notices: readonly PlacementNotice[] }) {
  const view = useRef<HTMLElement>(null);
  const recoverFocus = useFocusOnRemoval(view);
  useEffect(() => { view.current = document.getElementById("highbay-workspace-view"); }, []);
  return notices.map(({ operation, message, dismiss }) => (
    <div className="recovery-notice workspace-actions" key={operation} ref={recoverFocus}>
      <p id={"placement-" + operation} role="status">{message}</p>
      <Button variant="ghost" aria-describedby={"placement-" + operation} onClick={dismiss}>Dismiss</Button>
    </div>
  ));
}

// placementOutcome treats a lost reply, an unreadable success, or an
// undeclared server failure as unconfirmed for these two save operations.
function placementOutcome(result: Outcome<undefined>): PlacementOutcome {
  if (result.ok) return { kind: "saved" };
  // These routes declare conflict and not found refusals. A 503 can follow the save.
  if (result.status === 503 || replyUnconfirmed(result)) return { kind: "unconfirmed" };
  return { kind: "refused", message: result.message };
}

// placementVisible recognizes only affirmative workspace evidence for the
// requested revision, even if another tab has advanced other requests.
function placementVisible(operation: Placement, revision: ChangeRevision, workspace: WorkspaceOverview): boolean {
  if (operation === "defer_proposal") {
    return workspace.designing.some((item) => item.change_id === revision.change_id &&
      item.request_revision === revision.request_revision && item.deferral !== undefined);
  }
  const place = requestPlace(workspace, changeRevisionKey(revision));
  return place !== undefined && place !== "set_aside";
}
