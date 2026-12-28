// Proposal architecture evidence, inherited import file review, explicit
// keep-architecture consent, and separate architecture repair controls.
import React, { useContext, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import {
  Badge, Button, Checkbox, DetailPane, FileReviewPager, FileReviewRows, LinkButton, ModalDialog,
  ServiceImportSource, WorkspaceLink, WorkspaceReloadContext, WorkspaceWriteButton,
  useFocusOnRemoval, workspaceWriteAvailability, type FileReviewEntry,
} from "../../ui";
import { shortCommit } from "../../domain/adoption";
import { architectureViews } from "../../domain/design-path";
import { acceptedDrawingReviewID, architectureRepairTargetKey, drawingReviewStep } from "../../domain/drawing-review";
import { displayFilePath } from "../../domain/file-paths";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { replyUnconfirmed, type Failure, type Outcome } from "../../transport";
import type {
  ProposalArchitecture, ProposalImportFile, ProposalImportFiles,
  StudioAgreementBlocker, StudioAgreementReadiness, StudioSnapshot,
} from "../../types";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";

// DrawingLink names the same authored drawing the Architecture picker opens.
interface DrawingLink {
  view_key: string;
  title: string;
}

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
  onRefresh: () => Promise<boolean>;
}

// agreementArchitectureForProposal returns the architecture review binding only
// for the active unsaved proposal when evidence or a repair blocker is present.
export function agreementArchitectureForProposal(input: {
  currentDesign: boolean;
  saved?: true;
  snapshot: StudioSnapshot;
  visit?: number;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onRequestDesignChange?: () => void;
  onRefresh: () => Promise<boolean>;
}): AgreementArchitecture | undefined {
  const { currentDesign, saved, snapshot, visit, designAddress, onRequestDesignChange, onRefresh } = input;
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
    onRefresh,
  };
}

const IMPORT_PAGE_SIZE = 15;

// UnconfirmedRepairAction tracks a repair write whose HTTP reply was lost or
// returned an unconfirmed 503 so saved state can settle it without automatic
// background retries.
type UnconfirmedRepairAction =
  | { op: "start"; repairID: string }
  | { op: "abandon"; repairID: string }
  | { op: "continue"; repairID: string; landedCommit: string };

interface PendingRepairAction {
  scope: string;
  visit: number | undefined;
  op: "start" | "abandon" | "continue" | "refresh";
}

// RepairActionFeedback binds a refused repair request to the exact drawing
// review identity on screen when the user triggered it so a confirmed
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
  // prominent allows Continue this feature to take primary button emphasis
  // only when Agreement itself owns the view's primary action.
  prominent: boolean;
  // canAcceptArchitecture is true when architecture_choice is the only
  // remaining non-Skeptic blocker, so toggling explicit consent unlocks Agree.
  canAcceptArchitecture: boolean;
  keepArchitecture: boolean;
  onToggleKeepArchitecture: (keep: boolean) => void;
  onRequestDesignChange?: () => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  request: WorkspaceRequest;
  onRefresh: () => Promise<boolean>;
}

// architectureNeedsReview reports whether this proposal has an active
// architecture blocker or separate-repair state to present before Agreement.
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
// Agree (or Agree without review when skeptic_running is the only other one).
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
// repair lifecycle controls from the server's single ProposalArchitecture state.
export function ProposalArchitectureReview({
  changeID, revision, expectedCommit, visit, architecture, drawings, blockers, availability, prominent, canAcceptArchitecture, keepArchitecture,
  onToggleKeepArchitecture, onRequestDesignChange, designAddress, onNavigate, request, onRefresh,
}: ProposalArchitectureProps) {
  const repair = architecture?.separate_repair;
  const linkedRepairID = acceptedDrawingReviewID(repair);
  const abandonRepairID = repair?.type === "waiting"
    ? repair.value.change_id
    : repair?.type === "checkout_changed" && repair.value.step === "merge_repair"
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

  // Open a newly started repair only after a confirmed refresh on the same
  // proposal scope and initiating visit proves that exact repair is waiting.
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

  // openAbandonConfirmation binds the dialog to the clicked button and repair ID.
  function openAbandonConfirmation(repairID: string, opener: HTMLButtonElement) {
    setScoped((prev) => ({ ...prev, confirmAbandon: { repairID, opener } }));
  }

  async function handleAbandonRepair(repairChangeID: string) {
    await runRepairWrite("abandon", { op: "abandon", repairID: repairChangeID }, () => request("abandon_architecture_repair", {
      change_id: changeID, request_revision: revision, repair_change_id: repairChangeID,
    }), { closeAbandonModal: true });
  }

  async function handleContinueFeature(repairChangeID: string, landedCommit: string) {
    await runRepairWrite("continue", { op: "continue", repairID: repairChangeID, landedCommit }, () => request("continue_after_architecture_repair", {
      change_id: changeID, request_revision: revision, repair_change_id: repairChangeID, landed_commit: landedCommit,
    }));
  }

  const standaloneRepairBlocker = repairBlocker !== undefined && (repair === undefined || repair.type === "unavailable");
  const showRequestDesignChange = onRequestDesignChange !== undefined &&
    (hasEvidenceBlocker || (repair?.type === "needs_finished_flow" && missingFlowBlocker));

  return (
    <section ref={recoverSectionFocus} className="proposal-architecture" aria-label="Architecture review">
      <div className="proposal-architecture-header">
        <h3 ref={sectionHeadingRef} className="proposal-architecture-title" tabIndex={-1}>Architecture review</h3>
        <ArchitectureStatusBadge repair={repair} hasEvidenceBlocker={hasEvidenceBlocker}
          hasStandaloneRepairBlocker={standaloneRepairBlocker} />
      </div>

      {/* Standalone architecture_repair blocker (closed/invalid repair proposal or post-abandon checkout drift) */}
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

      {linkedRepairID === undefined ? null : (
        <div className="proposal-architecture-repair">
          <p id={repairDescriptionID} className="proposal-architecture-copy">
            {drawingReviewDescription(repair, hasInheritedImports)}
          </p>
          <div className="workspace-actions">
            {repair?.type === "ready_to_continue" ? (
              <WorkspaceWriteButton ref={recoverActionFocus} variant={prominent ? "primary" : "secondary"}
                availability={availability} busy={pending === "continue"}
                busyLabel="Continuing…" disabled={busy && pending !== "continue"}
                aria-describedby={repairDescriptionID}
                onClick={() => void handleContinueFeature(repair.value.change_id, repair.value.landed_commit)}>
                Continue this feature
              </WorkspaceWriteButton>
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

      {/* Separate drawing review lifecycle states */}
      {repair?.type === "needs_finished_flow" ? (
        <div className="proposal-architecture-note">
          <p className="proposal-architecture-copy">
            {missingFlowBlocker
              ? "The starting architecture has no complete Flow to verify in a separate drawing review, and this proposal still needs a complete Flow. Request a design change so the Architect adds one first."
              : "The starting architecture has no complete Flow to verify in a separate drawing review. Review the drawings here and include the architecture with this feature, which supplies the complete Flow."}
          </p>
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
      {hasChoiceBlocker && !hasEvidenceBlocker && !hasRepairBlocker &&
        (canAcceptArchitecture || (repair?.type === "available" && expectedCommit !== undefined)) ? (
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
          {repair?.type === "available" && expectedCommit !== undefined ? (
            <div className="proposal-architecture-separate">
              <WorkspaceWriteButton ref={recoverActionFocus} variant="secondary" availability={availability}
                busy={pending === "start"} busyLabel="Starting drawing review…" disabled={busy && pending !== "start"}
                onClick={() => void handleStartRepair(repair.value.repair_change_id)}>
                Review drawings separately
              </WorkspaceWriteButton>
              <p className="proposal-architecture-copy">
                Merge the drawings separately, then return here to continue this feature.{reviewKeepsImports}
              </p>
            </div>
          ) : null}
        </div>
      ) : null}

      {visibleUnconfirmed === null ? null : (
        <div className="proposal-architecture-feedback">
          <p className="proposal-architecture-copy" role="status">{unconfirmedRepairMessage(visibleUnconfirmed.op)}</p>
          <div className="workspace-actions">
            <Button ref={recoverActionFocus} variant="secondary" availability={availability}
              busy={pending === "refresh"} busyLabel="Refreshing…" disabled={busy && pending !== "refresh"}
              onClick={() => void handleRefreshStatus()}>
              Refresh status
            </Button>
          </div>
        </div>
      )}
      {renderActionFeedback(active.feedback, currentTargetKey, availability, pending, busy, recoverActionFocus,
        () => void handleRefreshStatus())}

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
function ArchitectureStatusBadge({ repair, hasEvidenceBlocker, hasStandaloneRepairBlocker }: {
  repair?: ProposalArchitecture["separate_repair"];
  hasEvidenceBlocker: boolean;
  hasStandaloneRepairBlocker: boolean;
}) {
  if (hasEvidenceBlocker) return <Badge variant="warning">Missing drawings</Badge>;
  if (hasStandaloneRepairBlocker) return <Badge variant="warning">Drawing review blocked</Badge>;
  const step = drawingReviewStep(repair);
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
          The drawing review changed, and Highbay couldn’t refresh its status.
        </p>
        <div className="workspace-actions">
          <Button ref={recoverFocus} variant="secondary" availability={availability}
            busy={pending === "refresh"} busyLabel="Refreshing…" disabled={busy && pending !== "refresh"}
            onClick={onRefreshStatus}>
            Refresh status
          </Button>
        </div>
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
// someone can advance the accepted drawing review.
function drawingReviewDescription(
  repair: ProposalArchitecture["separate_repair"] | undefined,
  hasInheritedImports: boolean,
): React.ReactNode {
  const continueImportNote = hasInheritedImports ? " Continuing doesn’t accept any import exceptions." : "";
  switch (repair?.type) {
    case "waiting":
      return "Merge the drawing review, then return here and choose Continue this feature.";
    case "checkout_changed":
      return <>
        {checkoutChangedMessage(repair.value.branch, repair.value.commit, repair.value.step)}
        {repair.value.step === "continue_feature" ? continueImportNote : ""}
      </>;
    case "landing_unavailable":
      return "Check the merge in the drawing review.";
    case "ready_to_continue":
      return `Continue to have the Architect update your proposal with the merged drawings.${continueImportNote}`;
    case "revising_feature":
      return "The Architect is updating your proposal with the merged drawings.";
    default:
      return null;
  }
}

// checkoutChangedMessage states the exact branch, commit, and recovery step.
function checkoutChangedMessage(
  branch: string,
  commit: string,
  step: "merge_repair" | "continue_feature" | "refresh_feature",
): React.ReactNode {
  const short = shortCommit(commit);
  switch (step) {
    case "merge_repair":
      return <>
        Switch to branch <code>{branch}</code> at commit <code title={commit}>{short}</code> to merge the separate drawing review,
        or take it out of the build and abandon it to keep working on your current checkout.
      </>;
    case "continue_feature":
      return <>
        Switch to branch <code>{branch}</code> at commit <code title={commit}>{short}</code> to continue this feature on the merged drawings.
      </>;
    case "refresh_feature":
      return <>
        Switch to branch <code>{branch}</code> at commit <code title={commit}>{short}</code> so the Architect can update this proposal.
      </>;
  }
}

// isUnconfirmedRepairReply treats lost replies and 503 save/read failures on
// the three architecture repair routes as unconfirmed so the page reads saved
// state instead of reporting an immediate transport error.
function isUnconfirmedRepairReply(failure: Failure): boolean {
  return failure.status === 503 || replyUnconfirmed(failure);
}

// isUnconfirmedSettled reports whether saved server state affirmatively
// confirms the outcome of an architecture repair write whose reply was lost.
function isUnconfirmedSettled(
  action: UnconfirmedRepairAction,
  repair: ProposalArchitecture["separate_repair"] | undefined,
): boolean {
  switch (action.op) {
    case "start":
      return acceptedDrawingReviewID(repair) !== undefined ||
        (repair?.type === "available" && repair.value.repair_change_id !== action.repairID);
    case "abandon": {
      if (repair?.type === "available" || repair?.type === "needs_finished_flow") return true;
      const reviewID = acceptedDrawingReviewID(repair);
      return reviewID !== undefined && reviewID !== action.repairID;
    }
    case "continue":
      switch (repair?.type) {
        case "revising_feature":
          return repair.value.change_id === action.repairID &&
            repair.value.landed_commit === action.landedCommit;
        case "checkout_changed":
          return repair.value.step === "refresh_feature" &&
            repair.value.change_id === action.repairID &&
            repair.value.commit === action.landedCommit;
        default:
          return false;
      }
  }
}

// unconfirmedRepairMessage states calmly that the server reply could not be
// confirmed and leaves refreshing or retrying to the owner without automatic
// background retries.
function unconfirmedRepairMessage(op: UnconfirmedRepairAction["op"]): string {
  switch (op) {
    case "start":
      return "Highbay couldn’t confirm whether the separate drawing review started.";
    case "abandon":
      return "Highbay couldn’t confirm whether the separate drawing review was abandoned.";
    case "continue":
      return "Highbay couldn’t confirm whether this feature continued.";
  }
}

// ProposalImportFilesPane lists committed files whose imports newly conflict
// with this proposal's service boundaries and opens individual file highlights
// in one non-modal side pane while preserving focus across reconnects.
function ProposalImportFilesPane({
  changeID, revision, expectedCommit, availability, opener, request, onClose,
}: {
  changeID: string;
  revision: string;
  expectedCommit: string;
  availability: WorkspaceActionAvailability;
  opener?: HTMLButtonElement;
  request: WorkspaceRequest;
  onClose: () => void;
}) {
  const [offset, setOffset] = useState(0);
  const [listAttempt, setListAttempt] = useState(0);
  const [listState, setListState] = useState<{
    page?: ProposalImportFiles; loading: boolean; error?: string;
  }>({ loading: true });
  const [selectedPath, setSelectedPath] = useState<string>();
  const [fileAttempt, setFileAttempt] = useState(0);
  const [fileState, setFileState] = useState<{
    value?: ProposalImportFile; loading: boolean; error?: string;
  }>({ loading: false });
  const body = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const rowRef = useRef<HTMLButtonElement | null>(null);
  const listScrollTop = useRef(0);

  useEffect(() => {
    const controller = new AbortController();
    setListState((prev) => ({ page: prev.page, loading: true, error: undefined }));
    void request("list_proposal_import_files", {
      change_id: changeID,
      request_revision: revision,
      expected_commit: expectedCommit,
      offset,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) setListState({ page: result.result, loading: false });
      else setListState((prev) => ({ page: prev.page, loading: false, error: result.message }));
    });
    return () => controller.abort();
  }, [changeID, revision, expectedCommit, offset, listAttempt, request]);

  useEffect(() => {
    if (selectedPath === undefined) return;
    const controller = new AbortController();
    setFileState({ loading: true });
    void request("get_proposal_import_file", {
      change_id: changeID,
      request_revision: revision,
      expected_commit: expectedCommit,
      path: selectedPath,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) setFileState({ value: result.result, loading: false });
      else setFileState({ loading: false, error: result.message });
    });
    return () => controller.abort();
  }, [changeID, revision, expectedCommit, selectedPath, fileAttempt, request]);

  useLayoutEffect(() => {
    if (body.current === null) return;
    if (selectedPath !== undefined) {
      body.current.scrollTop = 0;
      back.current?.focus({ preventScroll: true });
    } else if (rowRef.current !== null && rowRef.current.isConnected) {
      body.current.scrollTop = listScrollTop.current;
      rowRef.current.focus({ preventScroll: true });
      rowRef.current = null;
    }
  }, [selectedPath]);

  const page = listState.page;
  const entries: FileReviewEntry[] = (page?.files ?? []).map((item) => ({
    key: item.path,
    name: item.path,
  }));
  const hasPrevious = page !== undefined && page.offset > 0;
  const hasNext = page !== undefined && page.offset + page.files.length < page.total;

  return (
    <DetailPane place="side" title={selectedPath === undefined ? "Affected files" : displayFilePath(selectedPath)}
      returnTo={selectedPath === undefined ? "the proposal" : "affected files"}
      returnFocusTo={opener} bodyRef={body} sourcePositionKey={selectedPath} onClose={onClose}
      back={selectedPath === undefined ? undefined : { ref: back, onClick: () => setSelectedPath(undefined) }}>
      <div className="file-review-list" hidden={selectedPath !== undefined} aria-busy={listState.loading}>
        {listState.loading && page === undefined ? <p role="status">Loading affected files…</p> : null}
        {listState.error === undefined ? null : (
          <>
            <p className="workspace-error" role="alert">{listState.error}</p>
            <Button variant="secondary" availability={availability}
              onClick={() => setListAttempt((n) => n + 1)}>
              Try again
            </Button>
          </>
        )}
        {page === undefined ? null : page.total === 0 ? (
          <p role="status">No affected files found.</p>
        ) : (
          <>
            <FileReviewPager offset={page.offset} shown={page.files.length} total={page.total} unit="file"
              navigation={!hasPrevious && !hasNext ? undefined : {
                busy: listState.loading,
                availability,
                onPrevious: hasPrevious ? () => setOffset(Math.max(0, page.offset - IMPORT_PAGE_SIZE)) : undefined,
                onNext: hasNext ? () => setOffset(page.offset + IMPORT_PAGE_SIZE) : undefined,
              }} />
            <FileReviewRows label="Affected files" files={entries} disabled={listState.loading}
              availability={availability} onOpen={(filePath, button) => {
                rowRef.current = button;
                listScrollTop.current = body.current?.scrollTop ?? 0;
                setSelectedPath(filePath);
              }} />
          </>
        )}
      </div>
      {selectedPath === undefined ? null : (
        <div className="service-import-detail" aria-busy={fileState.loading}>
          {fileState.loading ? <p role="status">Loading file…</p> : null}
          {fileState.error === undefined ? null : (
            <>
              <p className="workspace-error" role="alert">{fileState.error}</p>
              <LinkButton variant="text" availability={availability}
                onClick={() => setFileAttempt((n) => n + 1)}>
                Try again
              </LinkButton>
            </>
          )}
          {fileState.value === undefined ? null : (
            <ServiceImportSource file={{ ...fileState.value, commit: expectedCommit }} />
          )}
        </div>
      )}
    </DetailPane>
  );
}
