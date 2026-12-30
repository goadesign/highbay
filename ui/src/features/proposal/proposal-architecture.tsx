// Proposal architecture evidence, inherited import file review, explicit
// keep-architecture consent, and separate drawing-review lifecycle controls.
import React, { useContext, useEffect, useId, useRef, useState } from "react";
import {
  Badge, Button, Checkbox, ModalDialog, WorkspaceLink, WorkspaceReloadContext, WorkspaceWriteButton,
  useFocusOnRemoval, workspaceWriteAvailability,
} from "../../ui";
import { shortCommit } from "../../domain/adoption";
import { architectureViews } from "../../domain/design-path";
import {
  acceptedDrawingReviewID, architectureRepairTargetKey, drawingReviewBlockedMessage,
  drawingReviewPrerequisiteNote, drawingReviewStep,
} from "../../domain/drawing-review";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { replyUnconfirmed, type Failure, type Outcome } from "../../transport";
import type {
  DrawingReviewContinuation, ProposalArchitecture, StudioAgreementBlocker, StudioAgreementReadiness, StudioSnapshot,
} from "../../types";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import { ProposalImportFilesPane } from "./proposal-import-files";

// DrawingLink names the same authored drawing the Architecture picker opens.
interface DrawingLink {
  view_key: string;
  title: string;
}

// ArchitectRefreshAction binds the one live destination the owner can open
// when an authorized proposal refresh waits on a stopped or failed Architect.
export type ArchitectRefreshAction =
  | { kind: "start"; onOpen: (opener: HTMLButtonElement) => void }
  | { kind: "restart"; restartLabel: string; onOpen: () => void };

// AgreementArchitecture binds the server's ProposalArchitecture evidence and
// blockers to the ProposalAgreement surface across Overview and Walk.
export interface AgreementArchitecture {
  evidence?: ProposalArchitecture;
  drawings: readonly DrawingLink[];
  blockers: readonly StudioAgreementBlocker[];
  expectedCommit?: string;
  visit?: number;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onRequestDesignChange?: () => void;
  architectAction?: ArchitectRefreshAction;
  onRefresh: () => Promise<boolean>;
}

// agreementArchitectureForProposal returns the architecture review binding only
// for the active unsaved proposal when evidence or a drawing-review blocker is present.
export function agreementArchitectureForProposal(input: {
  currentDesign: boolean;
  saved?: true;
  snapshot: StudioSnapshot;
  visit?: number;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onRequestDesignChange?: () => void;
  architectAction?: ArchitectRefreshAction;
  onRefresh: () => Promise<boolean>;
}): AgreementArchitecture | undefined {
  const { currentDesign, saved, snapshot, visit, designAddress, onRequestDesignChange, architectAction, onRefresh } = input;
  const blockers = snapshot.agreement?.blockers ?? [];
  if (!currentDesign || saved === true ||
      (snapshot.proposal_architecture === undefined && !blockers.some(({ kind }) => kind === "architecture_repair"))) {
    return undefined;
  }
  const evidence = snapshot.proposal_architecture;
  const views = architectureViews(snapshot);
  const drawings = [evidence?.system_context_view_keys[0], evidence?.services_view_keys[0]]
    .map((key) => views.find((view) => view.authored && view.view_key === key))
    .filter((view) => view !== undefined);
  return {
    evidence,
    drawings,
    blockers,
    expectedCommit: snapshot.repository_document_commit,
    visit,
    designAddress,
    onRequestDesignChange,
    architectAction,
    onRefresh,
  };
}

// UnconfirmedRepairAction tracks a drawing-review write whose HTTP reply was
// lost or returned an unconfirmed 503 so saved state can settle it without
// automatic background retries.
type UnconfirmedRepairAction =
  | { op: "start"; repairID: string }
  | { op: "abandon"; repairID: string }
  | { op: "continue"; kind: "continue" | "refresh"; repairID: string; branch: string; commit: string; continuationVersion: string }
  | { op: "notify"; repairID: string; branch: string; commit: string; continuationVersion: string };

interface PendingRepairAction {
  scope: string;
  visit: number | undefined;
  op: "start" | "abandon" | "continue" | "notify" | "refresh";
}

// RepairActionFeedback binds a refused drawing-review request to the exact
// target identity on screen when the user triggered it so a confirmed
// superseding refresh replaces the raw refusal without losing unresolved errors.
type RepairActionFeedback =
  | { kind: "conflict"; op: UnconfirmedRepairAction["op"]; targetKey: string; message: string }
  | { kind: "refresh_failed"; op: UnconfirmedRepairAction["op"]; targetKey: string; message: string }
  | { kind: "error"; targetKey: string; message: string };

interface ScopedRepairState {
  scope: string;
  visit: number | undefined;
  feedback: RepairActionFeedback | null;
  unconfirmed: UnconfirmedRepairAction | null;
  pendingNavigation: string | null;
  confirmAbandon: { repairID: string; opener: HTMLButtonElement } | null;
  importsOpen: boolean;
}

// initialScopedRepairState creates empty per-proposal UI state for one visit.
function initialScopedRepairState(scope: string, visit: number | undefined): ScopedRepairState {
  return {
    scope,
    visit,
    feedback: null,
    unconfirmed: null,
    pendingNavigation: null,
    confirmAbandon: null,
    importsOpen: false,
  };
}

export interface ProposalArchitectureProps {
  changeID: string;
  revision: string;
  expectedCommit?: string;
  // visit identifies the workspace navigation visit so late replies after
  // switching tasks never hijack navigation or leak status into another visit.
  visit?: number;
  architecture?: ProposalArchitecture;
  drawings: readonly DrawingLink[];
  blockers: readonly StudioAgreementBlocker[];
  availability: WorkspaceActionAvailability;
  // prominent allows the primary recovery or continuation button to take
  // primary emphasis only when Agreement itself owns the view's primary action.
  prominent: boolean;
  // canAcceptArchitecture is true when architecture_choice is the only
  // remaining non-Skeptic blocker, so toggling explicit consent unlocks Agree.
  canAcceptArchitecture: boolean;
  keepArchitecture: boolean;
  onToggleKeepArchitecture: (keep: boolean) => void;
  onRequestDesignChange?: () => void;
  architectAction?: ArchitectRefreshAction;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  request: WorkspaceRequest;
  onRefresh: () => Promise<boolean>;
}

// architectureNeedsReview reports whether this proposal has an active
// architecture blocker or separate drawing-review state to present before Agreement.
export function architectureNeedsReview(
  architecture: ProposalArchitecture | undefined,
  blockers: readonly StudioAgreementBlocker[],
): boolean {
  if (architecture !== undefined && architecture.separate_repair.type !== "unavailable") return true;
  return blockers.some(({ kind }) =>
    kind === "architecture_evidence" || kind === "architecture_choice" || kind === "architecture_repair");
}

// architectureOnlyAgreementBlocker reports whether architecture_choice is the
// only non-Skeptic blocker on Agreement, allowing explicit consent to unlock
// Agree (or Agree without the Skeptic’s review when skeptic_running is the only other one).
export function architectureOnlyAgreementBlocker(
  blockers: readonly StudioAgreementBlocker[],
): { choiceBlocker: StudioAgreementBlocker; skepticRunning: boolean } | undefined {
  const choiceBlocker = blockers.find(({ kind }) => kind === "architecture_choice");
  if (choiceBlocker === undefined) return undefined;
  let skepticRunning = false;
  for (const blocker of blockers) {
    if (blocker.kind === "architecture_choice") continue;
    if (blocker.kind === "skeptic_running") {
      skepticRunning = true;
      continue;
    }
    return undefined;
  }
  return { choiceBlocker, skepticRunning };
}

// canOfferAgreementAction allows the proposal to lead with Agreement when the
// person can proceed now, waive a pending review, or choose to keep the architecture.
export function canOfferAgreementAction(readiness: StudioAgreementReadiness | undefined): boolean {
  return readiness !== undefined && (readiness.state === "ready" ||
    readiness.state === "skeptic_running" ||
    architectureOnlyAgreementBlocker(readiness.blockers) !== undefined);
}

// ProposalArchitectureReview renders architecture drawing coverage, affected
// inherited import files, explicit keep-architecture consent, and separate
// drawing-review lifecycle controls from the server's single ProposalArchitecture state.
export function ProposalArchitectureReview({
  changeID, revision, expectedCommit, visit, architecture, drawings, blockers, availability, prominent, canAcceptArchitecture, keepArchitecture,
  onToggleKeepArchitecture, onRequestDesignChange, architectAction, designAddress, onNavigate, request, onRefresh,
}: ProposalArchitectureProps) {
  const repair = architecture?.separate_repair;
  const linkedRepairID = acceptedDrawingReviewID(repair);
  const inOpenBuild = (repair?.type === "waiting" || repair?.type === "checkout_changed") && repair.value.in_open_build;
  const abandonRepairID = (repair?.type === "waiting" || repair?.type === "checkout_changed") && !repair.value.in_open_build
    ? repair.value.change_id
    : undefined;
  const scopeKey = JSON.stringify([changeID, revision, expectedCommit ?? ""]);
  const [scoped, setScoped] = useState(() => initialScopedRepairState(scopeKey, visit));
  // Reset local confirmation, feedback, unconfirmed status, pending navigation,
  // and open pane when the reviewed proposal revision, commit, or visit changes.
  if (scoped.scope !== scopeKey || scoped.visit !== visit) {
    setScoped(initialScopedRepairState(scopeKey, visit));
  } else if (scoped.confirmAbandon !== null && scoped.confirmAbandon.repairID !== abandonRepairID) {
    setScoped({ ...scoped, confirmAbandon: null });
  }
  const active = scoped.scope === scopeKey && scoped.visit === visit
    ? scoped : initialScopedRepairState(scopeKey, visit);
  const confirmation = active.confirmAbandon?.repairID === abandonRepairID ? active.confirmAbandon : null;
  const [pendingAction, setPendingAction] = useState<PendingRepairAction | null>(null);
  const [importsOpener, setImportsOpener] = useState<HTMLButtonElement>();
  const choiceCheckboxID = useId();
  const repairDescriptionID = useId();
  const sectionHeadingRef = useRef<HTMLHeadingElement>(null);
  const recoverActionFocus = useFocusOnRemoval(sectionHeadingRef);
  const recoverSectionFocus = useFocusOnRemoval(sectionHeadingRef, "h1[tabindex='-1'], h2[tabindex='-1']");
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const writeAvailability = workspaceWriteAvailability(availability, requiresReload);
  const mountedRef = useRef(true);
  const scopeRef = useRef(scopeKey);
  const visitRef = useRef(visit);
  const onNavigateRef = useRef(onNavigate);
  scopeRef.current = scopeKey;
  visitRef.current = visit;
  onNavigateRef.current = onNavigate;

  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  const currentTargetKey = architectureRepairTargetKey(repair);
  const confirmedUnconfirmed = active.unconfirmed !== null && isUnconfirmedSettled(active.unconfirmed, repair);
  const visibleUnconfirmed = confirmedUnconfirmed ? null : active.unconfirmed;

  // Clear an unconfirmed status once saved server state affirmatively confirms
  // the outcome on this proposal scope and visit.
  useEffect(() => {
    if (!confirmedUnconfirmed || active.unconfirmed === null) return;
    setScoped((prev) => prev.scope === scopeKey && prev.visit === visit
      ? { ...prev, unconfirmed: null } : prev);
  }, [confirmedUnconfirmed, active.unconfirmed, scopeKey, visit]);

  // Open a newly started review only after a confirmed refresh on the same
  // proposal scope and initiating visit proves that exact review is waiting.
  useEffect(() => {
    if (active.pendingNavigation === null) return;
    const repairID = active.pendingNavigation;
    setScoped((prev) => prev.scope === scopeKey && prev.visit === visit && prev.pendingNavigation === repairID
      ? { ...prev, pendingNavigation: null } : prev);
    if (repair?.type === "waiting" && repair.value.change_id === repairID) {
      onNavigateRef.current({ kind: "change", id: repairID });
    }
  }, [active.pendingNavigation, repair, scopeKey, visit]);

  if (!architectureNeedsReview(architecture, blockers)) return null;

  const evidenceBlocker = blockers.find(({ kind }) => kind === "architecture_evidence");
  const hasEvidenceBlocker = evidenceBlocker !== undefined;
  const hasChoiceBlocker = blockers.some(({ kind }) => kind === "architecture_choice");
  const repairBlocker = blockers.find(({ kind }) => kind === "architecture_repair");
  const hasRepairBlocker = repairBlocker !== undefined;
  const missingFlowBlocker = blockers.some(({ kind }) => kind === "missing_flow_or_example");
  const originalGap = architecture !== undefined &&
    (architecture.original.system_context === "missing" || architecture.original.services === "missing");
  const inheritedCount = architecture?.inherited_imports.type === "checked"
    ? architecture.inherited_imports.value.occurrences : undefined;
  const hasInheritedImports = inheritedCount !== undefined && inheritedCount > 0;
  const importsUnavailable = architecture?.inherited_imports.type === "unavailable";
  const showOriginalProposal = linkedRepairID !== undefined &&
    (drawings.length > 0 || hasInheritedImports || importsUnavailable || hasEvidenceBlocker);
  const reviewKeepsImports = hasInheritedImports ? " The drawing review leaves existing imports unchanged." : "";
  const pending = pendingAction !== null && pendingAction.scope === scopeKey && pendingAction.visit === visit
    ? pendingAction.op : null;
  const busy = pending !== null;
  const canAct = writeAvailability === "available" && !busy;

  async function handleRefreshStatus() {
    if (busy || availability !== "available") return;
    const startedScope = scopeKey;
    const startedVisit = visit;
    const samePlace = () => mountedRef.current && scopeRef.current === startedScope && visitRef.current === startedVisit;
    setPendingAction({ scope: startedScope, visit: startedVisit, op: "refresh" });
    try {
      const refreshed = await onRefresh() === true;
      if (!refreshed || !samePlace()) return;
      setScoped((prev) => {
        if (prev.scope !== startedScope || prev.visit !== startedVisit) return prev;
        if (prev.feedback?.kind !== "refresh_failed") return prev;
        return {
          ...prev,
          feedback: {
            kind: "conflict",
            op: prev.feedback.op,
            targetKey: prev.feedback.targetKey,
            message: prev.feedback.message,
          },
        };
      });
    } finally {
      if (mountedRef.current) {
        setPendingAction((cur) => cur?.scope === startedScope && cur.visit === startedVisit ? null : cur);
      }
    }
  }

  async function runRepairWrite<T>(
    op: UnconfirmedRepairAction["op"],
    unconfirmedValue: UnconfirmedRepairAction,
    sendWrite: () => Promise<Outcome<T>>,
    options?: {
      closeAbandonModal?: boolean;
      navigationID?: (result: T) => string;
    },
  ) {
    if (!canAct) return;
    const startedScope = scopeKey;
    const startedVisit = visit;
    const startedTargetKey = currentTargetKey;
    const closeAbandon = options?.closeAbandonModal === true;
    const samePlace = () => mountedRef.current && scopeRef.current === startedScope && visitRef.current === startedVisit;
    const updateHere = (patch: Partial<typeof scoped>) => setScoped((prev) =>
      prev.scope === startedScope && prev.visit === startedVisit ? { ...prev, ...patch } : prev);
    setPendingAction({ scope: startedScope, visit: startedVisit, op });
    updateHere({ feedback: null, unconfirmed: null, pendingNavigation: null });
    try {
      const outcome = await sendWrite();
      if (!samePlace()) return;
      if (outcome.ok) {
        const refreshed = await onRefresh() === true;
        if (!samePlace()) return;
        updateHere({
          ...(closeAbandon ? { confirmAbandon: null } : {}),
          feedback: null,
          unconfirmed: null,
          pendingNavigation: refreshed && options?.navigationID !== undefined ? options.navigationID(outcome.result) : null,
        });
        return;
      }
      if (outcome.kind === "reload") {
        if (closeAbandon) updateHere({ confirmAbandon: null });
        return;
      }
      if (isUnconfirmedRepairReply(outcome)) {
        if (!closeAbandon) updateHere({ feedback: null, unconfirmed: unconfirmedValue, pendingNavigation: null });
        await onRefresh();
        if (closeAbandon && samePlace()) {
          updateHere({ confirmAbandon: null, feedback: null, unconfirmed: unconfirmedValue, pendingNavigation: null });
        }
        return;
      }
      if (outcome.status === 409) {
        const refreshed = await onRefresh() === true;
        if (!samePlace()) return;
        updateHere({
          ...(closeAbandon ? { confirmAbandon: null } : {}),
          feedback: {
            kind: refreshed ? "conflict" : "refresh_failed",
            op,
            targetKey: startedTargetKey,
            message: outcome.message,
          },
          unconfirmed: null,
          pendingNavigation: null,
        });
        return;
      }
      updateHere({
        ...(closeAbandon ? { confirmAbandon: null } : {}),
        feedback: { kind: "error", targetKey: startedTargetKey, message: outcome.message },
        unconfirmed: null,
        pendingNavigation: null,
      });
    } finally {
      if (mountedRef.current) {
        setPendingAction((cur) => cur?.scope === startedScope && cur.visit === startedVisit ? null : cur);
      }
    }
  }

  async function handleStartRepair(repairChangeID: string) {
    if (expectedCommit === undefined) return;
    await runRepairWrite("start", { op: "start", repairID: repairChangeID }, () => request("start_architecture_repair", {
      change_id: changeID, request_revision: revision, expected_commit: expectedCommit, repair_change_id: repairChangeID,
    }), { navigationID: (result) => result.change_id });
  }

  // openAbandonConfirmation binds the dialog to the clicked button and review ID.
  function openAbandonConfirmation(repairID: string, opener: HTMLButtonElement) {
    setScoped((prev) => ({ ...prev, confirmAbandon: { repairID, opener } }));
  }

  async function handleAbandonRepair(repairChangeID: string) {
    await runRepairWrite("abandon", { op: "abandon", repairID: repairChangeID }, () => request("abandon_architecture_repair", {
      change_id: changeID, request_revision: revision, repair_change_id: repairChangeID,
    }), { closeAbandonModal: true });
  }

  async function handleContinueFeature(
    continuation: DrawingReviewContinuation,
    kind: "continue" | "refresh",
  ) {
    await runRepairWrite("continue", {
      op: "continue",
      kind,
      repairID: continuation.change_id,
      branch: continuation.branch,
      commit: continuation.commit,
      continuationVersion: continuation.continuation_version,
    }, () => request("continue_after_architecture_repair", {
      change_id: changeID,
      request_revision: revision,
      repair_change_id: continuation.change_id,
      branch: continuation.branch,
      commit: continuation.commit,
      continuation_version: continuation.continuation_version,
    }));
  }

  async function handleNotifyArchitect(
    repairChangeID: string, branch: string, commit: string, continuationVersion: string,
  ) {
    await runRepairWrite("notify", {
      op: "notify", repairID: repairChangeID, branch, commit, continuationVersion,
    }, () => request("send_brief_to_architect", {
      change_id: changeID,
    }));
  }

  const standaloneRepairBlocker = repairBlocker !== undefined && (repair === undefined || repair.type === "unavailable");
  const showRequestDesignChange = onRequestDesignChange !== undefined &&
    (hasEvidenceBlocker || (repair?.type === "needs_finished_flow" && missingFlowBlocker));
  const showSeparateChoice = hasChoiceBlocker && !hasEvidenceBlocker && !hasRepairBlocker &&
    repair?.type === "available" && expectedCommit !== undefined;
  const repairRowHasRefresh = repair?.type === "merge_pending" || repair?.type === "landing_unavailable" ||
    repair?.type === "checkout_required";
  const blockedHasRefresh = repair?.type === "blocked" && repair.value.reason === "prerequisites_unavailable";
  // When a linked drawing-review write is uncertain or a 409 refresh fails,
  // direct primary emphasis to Check status while leaving retry enabled.
  const checkStatusLeads = linkedRepairID !== undefined && prominent &&
    (visibleUnconfirmed !== null ||
      (active.feedback?.kind === "refresh_failed" && currentTargetKey === active.feedback.targetKey));
  const repairActionProminent = prominent && !checkStatusLeads;

  // Place lost-reply notices, Check status, and action errors immediately
  // beneath the button row that caused them instead of at the bottom of the card.
  function renderFeedback(omitCheckButton: boolean): React.ReactNode {
    const unconfirmedBlock = visibleUnconfirmed === null ? null : (
      <div className="proposal-architecture-feedback">
        <p className="proposal-architecture-copy" role="status">{unconfirmedRepairMessage(visibleUnconfirmed)}</p>
        {omitCheckButton ? null : (
          <div className="workspace-actions">
            <Button ref={recoverActionFocus} variant={checkStatusLeads ? "primary" : "secondary"}
              availability={availability} busy={pending === "refresh"} busyLabel="Checking…"
              disabled={busy && pending !== "refresh"} onClick={() => void handleRefreshStatus()}>
              Check status
            </Button>
          </div>
        )}
      </div>
    );
    const feedbackBlock = renderActionFeedback(
      active.feedback, currentTargetKey, availability, pending, busy, recoverActionFocus,
      () => void handleRefreshStatus(), omitCheckButton, checkStatusLeads,
    );
    return (unconfirmedBlock !== null || feedbackBlock !== null) ? <>{unconfirmedBlock}{feedbackBlock}</> : null;
  }

  const feedbackInRepairRow = linkedRepairID !== undefined;
  const feedbackInSeparateRow = !feedbackInRepairRow && showSeparateChoice;
  const feedbackInBlockedRow = !feedbackInRepairRow && !feedbackInSeparateRow && blockedHasRefresh;
  const fallbackFeedback = !feedbackInRepairRow && !feedbackInSeparateRow && !feedbackInBlockedRow
    ? renderFeedback(false) : null;

  return (
    <section ref={recoverSectionFocus} className="proposal-architecture" aria-label="Architecture review">
      <div className="proposal-architecture-header">
        <h3 ref={sectionHeadingRef} className="proposal-architecture-title" tabIndex={-1}>Architecture review</h3>
        <ArchitectureStatusBadge repair={repair} hasEvidenceBlocker={hasEvidenceBlocker}
          hasStandaloneRepairBlocker={standaloneRepairBlocker}
          architectRecovery={architectAction?.kind} />
      </div>

      {/* Standalone architecture_repair blocker (closed/invalid drawing review or post-abandon checkout drift) */}
      {standaloneRepairBlocker ? (
        <div className="proposal-architecture-repair">
          <p className="proposal-architecture-copy">{repairBlocker.message}</p>
          {architecture === undefined && repairBlocker.target_key !== undefined ? (
            <div className="workspace-actions">
              <WorkspaceLink variant="accent" address={{ kind: "change", id: repairBlocker.target_key }} onNavigate={onNavigate}>
                Open original feature
              </WorkspaceLink>
            </div>
          ) : null}
        </div>
      ) : null}

      {fallbackFeedback}

      {linkedRepairID === undefined ? null : (
        <div className="proposal-architecture-repair">
          <p id={repairDescriptionID} className="proposal-architecture-copy">
            {drawingReviewDescription(repair, inheritedCount, architectAction)}
          </p>
          <div className="workspace-actions">
            {repair?.type === "ready_to_continue" ? (
              <WorkspaceWriteButton ref={recoverActionFocus} variant={repairActionProminent ? "primary" : "secondary"}
                availability={availability} busy={pending === "continue"}
                busyLabel="Continuing…" disabled={busy && pending !== "continue"}
                aria-describedby={repairDescriptionID}
                onClick={() => void handleContinueFeature(repair.value, "continue")}>
                Continue this feature
              </WorkspaceWriteButton>
            ) : repair?.type === "external_merge" || repair?.type === "new_checkout" ? (
              <WorkspaceWriteButton ref={recoverActionFocus} variant={repairActionProminent ? "primary" : "secondary"}
                availability={availability} busy={pending === "continue"}
                busyLabel="Refreshing proposal…" disabled={busy && pending !== "continue"}
                aria-describedby={repairDescriptionID}
                onClick={() => void handleContinueFeature(repair.value, "refresh")}>
                Refresh proposal
              </WorkspaceWriteButton>
            ) : repair?.type === "revising_feature" && repair.value.notice !== "none" ? (
              <WorkspaceWriteButton ref={recoverActionFocus} variant={repairActionProminent ? "primary" : "secondary"}
                availability={availability} busy={pending === "notify"}
                busyLabel={repair.value.notice === "retry" ? "Retrying…" : "Sending…"}
                disabled={busy && pending !== "notify"}
                aria-describedby={repairDescriptionID}
                onClick={() => void handleNotifyArchitect(
                  repair.value.change_id, repair.value.branch, repair.value.commit, repair.value.continuation_version,
                )}>
                {repair.value.notice === "retry" ? "Retry notification" : "Send to Architect"}
              </WorkspaceWriteButton>
            ) : repair?.type === "revising_feature" && architectAction !== undefined ? (
              <Button ref={recoverActionFocus} variant={repairActionProminent ? "primary" : "secondary"}
                availability={availability} disabled={busy} aria-describedby={repairDescriptionID}
                onClick={(event) => architectAction.kind === "restart"
                  ? architectAction.onOpen()
                  : architectAction.onOpen(event.currentTarget)}>
                {architectAction.kind === "restart" ? "Open activity" : "Open Models"}
              </Button>
            ) : repairRowHasRefresh ? (
              <Button ref={recoverActionFocus} variant={checkStatusLeads ? "primary" : "secondary"}
                availability={availability} busy={pending === "refresh"} busyLabel="Checking…"
                disabled={busy && pending !== "refresh"} onClick={() => void handleRefreshStatus()}>
                Check status
              </Button>
            ) : null}
            {inOpenBuild ? (
              <WorkspaceLink variant="accent" address={{ kind: "build" }} onNavigate={onNavigate}>
                Open build
              </WorkspaceLink>
            ) : null}
            <WorkspaceLink variant="accent" address={{ kind: "change", id: linkedRepairID }} onNavigate={onNavigate}>
              Open drawing review
            </WorkspaceLink>
            {abandonRepairID === undefined ? null : (
              <Button ref={recoverActionFocus} variant="ghost" availability={availability} disabled={busy}
                onClick={(event) => openAbandonConfirmation(abandonRepairID, event.currentTarget)}>
                Abandon drawing review
              </Button>
            )}
          </div>
          {renderFeedback(repairRowHasRefresh)}
        </div>
      )}

      {showOriginalProposal ? <h4 className="proposal-architecture-title">Original proposal</h4> : null}

      {/* Drawing coverage summary and deep links into Architecture views */}
      {evidenceBlocker !== undefined ? (
        <p className="proposal-architecture-copy">{evidenceBlocker.message}</p>
      ) : linkedRepairID === undefined && originalGap ? (
        <p className="proposal-architecture-copy">{describeOriginalGap(architecture)}</p>
      ) : null}
      {drawings.length > 0 ? (
        <div className="workspace-actions">
          {drawings.map((drawing) => (
            <WorkspaceLink key={drawing.view_key} variant="accent"
              address={designAddress({ kind: "architecture", viewKey: drawing.view_key })} onNavigate={onNavigate}>
              Open {drawing.title}
            </WorkspaceLink>
          ))}
        </div>
      ) : null}

      {/* Inherited committed-file imports comparison */}
      {hasInheritedImports ? (
        <div className="proposal-architecture-imports">
          <p className="proposal-architecture-copy">
            {inheritedCount === 1
              ? "1 import from the starting commit conflicts with this proposal’s service boundaries."
              : `${inheritedCount} imports from the starting commit conflict with this proposal’s service boundaries.`}
          </p>
          {expectedCommit === undefined ? null : (
            <div className="workspace-actions">
              <Button variant="secondary" availability={availability} onClick={(event) => {
                setImportsOpener(event.currentTarget);
                setScoped((prev) => ({ ...prev, importsOpen: true }));
              }}>
                Review affected files
              </Button>
            </div>
          )}
        </div>
      ) : importsUnavailable && !hasEvidenceBlocker ? (
        <p className="proposal-architecture-copy">
          Highbay could not finish comparing existing imports on the committed files.
        </p>
      ) : null}

      {/* Separate drawing review pre-start notes (missing flow, moved checkout, or blocked prerequisites) */}
      {repair?.type === "needs_finished_flow" ? (
        <div className="proposal-architecture-note">
          <p className="proposal-architecture-copy">
            {missingFlowBlocker
              ? "The starting architecture has no complete Flow to verify in a separate drawing review, and this proposal still needs a complete Flow. Request a design change so the Architect adds one first."
              : "The starting architecture has no complete Flow to verify in a separate drawing review. Review the drawings here and include the architecture with this feature, which supplies the complete Flow."}
          </p>
        </div>
      ) : repair?.type === "starting_checkout_changed" ? (
        <div className="proposal-architecture-note">
          <p className="proposal-architecture-copy">
            Separate drawing review is available only on a local branch at commit{" "}
            <code title={repair.value.starting_commit}>{shortCommit(repair.value.starting_commit)}</code>.
          </p>
        </div>
      ) : repair?.type === "blocked" ? (
        <div className="proposal-architecture-note">
          <p className="proposal-architecture-copy">{drawingReviewBlockedMessage(repair.value.reason)}</p>
          {blockedHasRefresh ? (
            <div className="workspace-actions">
              <Button ref={recoverActionFocus} variant="secondary" availability={availability}
                busy={pending === "refresh"} busyLabel="Checking…" disabled={busy && pending !== "refresh"}
                onClick={() => void handleRefreshStatus()}>
                Check status
              </Button>
            </div>
          ) : null}
          {feedbackInBlockedRow ? renderFeedback(true) : null}
        </div>
      ) : null}

      {/* Single recovery CTA for missing drawings or missing flow */}
      {showRequestDesignChange ? (
        <div className="workspace-actions">
          <Button variant="secondary" availability={availability} onClick={onRequestDesignChange}>
            Request a design change
          </Button>
        </div>
      ) : null}

      {/* Explicit consent to keep architecture (when ready for Agreement) + optional separate drawing review */}
      {hasChoiceBlocker && !hasEvidenceBlocker && !hasRepairBlocker && (canAcceptArchitecture || showSeparateChoice) ? (
        <div className="proposal-architecture-choice">
          {canAcceptArchitecture ? (
            <label className="proposal-architecture-consent" htmlFor={choiceCheckboxID}>
              <Checkbox ref={recoverActionFocus} id={choiceCheckboxID} availability={writeAvailability} disabled={busy}
                checked={keepArchitecture} onChange={(event) => {
                  setScoped((prev) => prev.scope === scopeKey && prev.visit === visit &&
                    isSupersededFeedback(prev.feedback, currentTargetKey)
                    ? { ...prev, feedback: null } : prev);
                  onToggleKeepArchitecture(event.currentTarget.checked);
                }} />
              <span>{keepConsentLabel(originalGap, inheritedCount)}</span>
            </label>
          ) : null}
          {showSeparateChoice && repair?.type === "available" ? (
            <div className="proposal-architecture-separate">
              <WorkspaceWriteButton ref={recoverActionFocus} variant="secondary" availability={availability}
                busy={pending === "start"} busyLabel="Starting drawing review…" disabled={busy && pending !== "start"}
                onClick={() => void handleStartRepair(repair.value.repair_change_id)}>
                Review drawings separately
              </WorkspaceWriteButton>
              <p className="proposal-architecture-copy">
                Merge the drawings separately, then return here to continue this feature.{reviewKeepsImports}
                {drawingReviewPrerequisiteNote(repair.value.prerequisites)}
              </p>
              {renderFeedback(false)}
            </div>
          ) : null}
        </div>
      ) : null}

      {abandonRepairID === undefined ? null : (
        <ModalDialog id="workspace-abandon-architecture-repair" open={confirmation !== null}
          title="Abandon separate drawing review?" availability={availability}
          dismissible={!busy} opener={confirmation?.opener} returnFocusTo={() => sectionHeadingRef.current}
          onClose={() => { if (!busy) setScoped((prev) => ({ ...prev, confirmAbandon: null })); }}
          footer={<>
            <WorkspaceWriteButton variant="secondary" availability={availability} busy={pending === "abandon"}
              busyLabel="Abandoning…" onClick={() => void handleAbandonRepair(abandonRepairID)}>
              Abandon drawing review
            </WorkspaceWriteButton>
            <Button variant="primary" disabled={busy} onClick={() => setScoped((prev) => ({ ...prev, confirmAbandon: null }))}>
              Keep waiting
            </Button>
          </>}>
          <p>
            Stopping the separate drawing review returns this feature to its architecture choice.
            If the drawing review is already in an open build, take it out of the build first.
          </p>
        </ModalDialog>
      )}

      {active.importsOpen && expectedCommit !== undefined ? (
        <ProposalImportFilesPane
          changeID={changeID}
          revision={revision}
          expectedCommit={expectedCommit}
          availability={availability}
          opener={importsOpener}
          request={request}
          onClose={() => setScoped((prev) => ({ ...prev, importsOpen: false }))}
        />
      ) : null}
    </section>
  );
}

// ArchitectureStatusBadge highlights active drawing review or missing-evidence states.
function ArchitectureStatusBadge({ repair, hasEvidenceBlocker, hasStandaloneRepairBlocker, architectRecovery }: {
  repair?: ProposalArchitecture["separate_repair"];
  hasEvidenceBlocker: boolean;
  hasStandaloneRepairBlocker: boolean;
  architectRecovery?: ArchitectRefreshAction["kind"];
}) {
  if (hasEvidenceBlocker) return <Badge variant="warning">Missing drawings</Badge>;
  if (hasStandaloneRepairBlocker) return <Badge variant="warning">Drawing review blocked</Badge>;
  const step = drawingReviewStep(repair, architectRecovery);
  return step === undefined ? null : <Badge variant={step.variant}>{step.badge}</Badge>;
}

// isSupersededFeedback reports whether a 409 refusal was resolved by a
// confirmed refresh onto a different drawing-review target identity.
function isSupersededFeedback(feedback: RepairActionFeedback | null, currentTargetKey: string): boolean {
  return feedback !== null &&
    (feedback.kind === "conflict" || feedback.kind === "refresh_failed") &&
    currentTargetKey !== feedback.targetKey;
}

// supersededRefusalMessage states concisely and without input assumptions that
// the drawing review changed so the refused action did not take effect.
function supersededRefusalMessage(op: UnconfirmedRepairAction["op"]): string {
  switch (op) {
    case "start":
      return "The drawing review changed. Highbay couldn’t start that review.";
    case "abandon":
      return "The drawing review changed. Highbay couldn’t abandon that review.";
    case "continue":
      return "The drawing review changed. Highbay couldn’t continue this feature.";
    case "notify":
      return "The drawing review changed. Highbay couldn’t notify the Architect.";
  }
}

// renderActionFeedback shows calm status on a confirmed superseding change, an
// inline refresh control when a 409 refresh failed, and an alert while the
// refused target still applies.
function renderActionFeedback(
  feedback: RepairActionFeedback | null,
  currentTargetKey: string,
  availability: WorkspaceActionAvailability,
  pending: PendingRepairAction["op"] | null,
  busy: boolean,
  recoverFocus: React.RefCallback<HTMLElement>,
  onRefreshStatus: () => void,
  omitCheckButton: boolean,
  prominentCheck: boolean,
): React.ReactNode {
  if (feedback === null) return null;
  if (feedback.kind === "error") {
    if (currentTargetKey !== feedback.targetKey) return null;
    return <p className="workspace-error" role="alert">{feedback.message}</p>;
  }
  if (currentTargetKey !== feedback.targetKey) {
    return <p className="proposal-architecture-copy" role="status">{supersededRefusalMessage(feedback.op)}</p>;
  }
  if (feedback.kind === "refresh_failed") {
    return (
      <div className="proposal-architecture-feedback">
        <p className="workspace-error" role="alert">
          The drawing review changed, and Highbay couldn’t load its current status. Check status to try again.
        </p>
        {omitCheckButton ? null : (
          <div className="workspace-actions">
            <Button ref={recoverFocus} variant={prominentCheck ? "primary" : "secondary"}
              availability={availability} busy={pending === "refresh"} busyLabel="Checking…"
              disabled={busy && pending !== "refresh"} onClick={onRefreshStatus}>
              Check status
            </Button>
          </div>
        )}
      </div>
    );
  }
  return <p className="workspace-error" role="alert">{feedback.message}</p>;
}

// describeOriginalGap turns missing starting view coverage into one plain line.
function describeOriginalGap(architecture: ProposalArchitecture): string {
  const missingOriginal: string[] = [];
  if (architecture.original.system_context === "missing") missingOriginal.push("System context");
  if (architecture.original.services === "missing") missingOriginal.push("Services");
  if (missingOriginal.length === 0) return "";
  return `This proposal adds missing ${missingOriginal.join(" and ")} coverage.`;
}

// keepConsentLabel names the exact architecture commitment the person accepts.
function keepConsentLabel(originalGap: boolean, inheritedCount: number | undefined): string {
  const hasImports = inheritedCount !== undefined && inheritedCount > 0;
  const importsLabel = inheritedCount === 1
    ? "1 existing import exception"
    : `${inheritedCount ?? 0} existing import exceptions`;
  if (originalGap && hasImports) {
    return `Include the architecture drawings and accept ${importsLabel} with this feature`;
  }
  if (hasImports) {
    return `Accept ${importsLabel} with this feature`;
  }
  return "Include the architecture drawings with this feature";
}

// drawingReviewDescription explains what the feature is waiting for and how
// someone can advance the accepted drawing review without rewinding Git.
function drawingReviewDescription(
  repair: ProposalArchitecture["separate_repair"] | undefined,
  inheritedCount: number | undefined,
  architectAction: ArchitectRefreshAction | undefined,
): React.ReactNode {
  const hasInheritedImports = inheritedCount !== undefined && inheritedCount > 0;
  const exceptionsNoun = inheritedCount === 1 ? "the import exception below" : "the import exceptions below";
  const continueImportNote = hasInheritedImports ? ` Continuing won’t accept ${exceptionsNoun}.` : "";
  const refreshImportNote = hasInheritedImports ? ` Refreshing won’t accept ${exceptionsNoun}.` : "";
  switch (repair?.type) {
    case "waiting":
      return repair.value.in_open_build
        ? "This drawing review is in the open build. Merge it there, then return here and choose Continue this feature, or open Build to set it aside first."
        : "Merge the drawing review, then return here and choose Continue this feature.";
    case "checkout_changed": {
      const short = shortCommit(repair.value.commit);
      return repair.value.in_open_build ? <>
        This drawing review can merge only when branch <code>{repair.value.branch}</code> is at commit <code title={repair.value.commit}>{short}</code>.
        Open Build to set it aside before abandoning it to keep working on your current checkout instead.
      </> : <>
        This drawing review can merge only when branch <code>{repair.value.branch}</code> is at commit <code title={repair.value.commit}>{short}</code>.
        Abandon the drawing review to keep working on your current checkout instead.
      </>;
    }
    case "merge_pending":
      return "A drawing review merge is still pending. Open the drawing review to check it, or check status here.";
    case "landing_unavailable":
      return "Highbay couldn’t read the drawing review’s merge status right now. Check status to try again, or open the drawing review.";
    case "checkout_required":
      return "Check out a local branch, then check status to continue this feature.";
    case "ready_to_continue": {
      const { branch, commit, landed_commit: landed } = repair.value;
      if (commit !== landed) {
        return <>
          The merged drawings (<code title={landed}>{shortCommit(landed)}</code>) are in the history of{" "}
          <code>{branch}</code> at <code title={commit}>{shortCommit(commit)}</code>.
          The Architect will update this proposal using that commit.{continueImportNote}
        </>;
      }
      return `Continue to have the Architect update your proposal with the merged drawings.${continueImportNote}`;
    }
    case "external_merge": {
      const { branch, commit } = repair.value;
      return <>
        The Architect will update this proposal using <code>{branch}</code> at{" "}
        <code title={commit}>{shortCommit(commit)}</code>.{refreshImportNote}
      </>;
    }
    case "new_checkout": {
      const { branch, commit } = repair.value;
      return <>
        Highbay couldn’t confirm the drawings were merged into <code>{branch}</code> at{" "}
        <code title={commit}>{shortCommit(commit)}</code>. The Architect will update this proposal using that commit.
        {refreshImportNote}
      </>;
    }
    case "revising_feature": {
      const { branch, commit, notice } = repair.value;
      if (notice === "continue") {
        return <>
          This proposal is ready to refresh on <code>{branch}</code> at <code title={commit}>{shortCommit(commit)}</code>,
          and Highbay still needs to notify the Architect.
        </>;
      }
      if (notice === "retry") {
        return <>
          Highbay couldn’t confirm whether the Architect received the notification to refresh this proposal on <code>{branch}</code> at{" "}
          <code title={commit}>{shortCommit(commit)}</code>.
        </>;
      }
      if (architectAction?.kind === "restart") {
        return <>
          This proposal is ready to refresh on <code>{branch}</code> at <code title={commit}>{shortCommit(commit)}</code>,
          but the Architect needs a restart. Open Activity, then choose {architectAction.restartLabel}.
        </>;
      }
      if (architectAction?.kind === "start") {
        return <>
          This proposal is ready to refresh on <code>{branch}</code> at <code title={commit}>{shortCommit(commit)}</code>,
          but the Architect isn’t running. Open Models, then choose Start Architect.
        </>;
      }
      return <>
        Waiting for the Architect to update this proposal on <code>{branch}</code> at <code title={commit}>{shortCommit(commit)}</code>.
      </>;
    }
    default:
      return null;
  }
}

// isUnconfirmedRepairReply treats lost replies and 503 save/read failures on
// drawing-review writes as unconfirmed so the page reads saved state instead
// of reporting an immediate transport error.
function isUnconfirmedRepairReply(failure: Failure): boolean {
  return failure.status === 503 || replyUnconfirmed(failure);
}

// isUnconfirmedSettled reports whether saved server state affirmatively
// confirms the outcome of a drawing-review write whose reply was lost.
function isUnconfirmedSettled(
  action: UnconfirmedRepairAction,
  repair: ProposalArchitecture["separate_repair"] | undefined,
): boolean {
  switch (action.op) {
    case "start":
      return acceptedDrawingReviewID(repair) !== undefined ||
        (repair?.type === "available" && repair.value.repair_change_id !== action.repairID);
    case "abandon": {
      if (repair?.type === "available" || repair?.type === "needs_finished_flow" ||
          repair?.type === "starting_checkout_changed" || repair?.type === "blocked") {
        return true;
      }
      const reviewID = acceptedDrawingReviewID(repair);
      return reviewID !== undefined && reviewID !== action.repairID;
    }
    case "continue":
      return repair?.type === "revising_feature" &&
        repair.value.change_id === action.repairID &&
        repair.value.branch === action.branch &&
        repair.value.commit === action.commit &&
        repair.value.continuation_version === action.continuationVersion;
    case "notify":
      return repair?.type === "revising_feature" &&
        repair.value.change_id === action.repairID &&
        repair.value.branch === action.branch &&
        repair.value.commit === action.commit &&
        repair.value.continuation_version === action.continuationVersion &&
        repair.value.notice === "none";
  }
}

// unconfirmedRepairMessage states calmly that the server reply could not be
// confirmed, directs the owner to check status first, and leaves retrying
// available without automatic background retries.
function unconfirmedRepairMessage(action: UnconfirmedRepairAction): string {
  switch (action.op) {
    case "start":
      return "Highbay couldn’t confirm whether the separate drawing review started. Check status before trying again.";
    case "abandon":
      return "Highbay couldn’t confirm whether the separate drawing review was abandoned. Check status before trying again.";
    case "continue":
      return action.kind === "refresh"
        ? "Highbay couldn’t confirm whether the proposal refresh started. Check status before trying again."
        : "Highbay couldn’t confirm whether this feature continued. Check status before trying again.";
    case "notify":
      return "Highbay couldn’t confirm whether the Architect was notified. Check status before trying again.";
  }
}
