// Validate organizes the verified result into three inline tabs — Overview,
// Try it live, and Evidence & runs — keeping Approve and merge clear above the fold.
import React, { useLayoutEffect, useRef, useState } from "react";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import { changeRevisionKey, workspaceURL, type VerdictAddress, type VerdictTab, type WorkspaceAddress } from "../../domain/journey";
import type {
  AgreedChangeSummary, AgreementIndependentReview, BuildVerificationList, LiveTargetStatus, MergedBranch,
  MergeReview, ModelConnection, Operations, SkepticFinding, VerificationReviewResult, WorkspaceVerdict,
} from "../../types";
import {
  Badge, BuildScopeCard, Button, Icon, Ledger, LedgerRow, LinkButton, ModalDialog, ProgressChecklist, StageLead, StageRail,
  WorkspaceLink, WorkspaceReloadContext, WorkspaceStage, WorkspaceWriteButton, renderMessageMarkdown,
} from "../../ui";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import type { VerdictReplyRecovery } from "../../workspace-verdict-actions";
import { missingTestsNoun, verificationPassed } from "../../domain/verification";
import { MergeReviewPane, useMergeReview, VerdictReplyNotice } from "./merge-review";
import {
  LiveTrialPanel, type LiveTrialDraft, type LiveTrialOperation, type LiveTrialQuestion, type LiveTrialStart,
  type LiveTrialVersion,
} from "./live-trial-panel";
import { CheckAgainButton, VerificationEvidencePanel, VerificationGroups } from "./verification-evidence";
import {
  agreementAddress, formatVerificationEnvironment, verificationAgreedFlows,
  verificationAdditionalScenarios, verificationChecklist, verificationEarlierFailures, verificationFlows,
  verificationHeading, verificationTime,
} from "./verification-model";

// PreviousVerifiedResult contains the exact agreements on the earlier mergeable result.
export interface PreviousVerifiedResult {
  agreements: readonly AgreedChangeSummary[];
  runID: string;
  merge: (review: MergeReview) => Promise<"stale" | "settled">;
}

// VerdictLiveTrial binds the inline Try it live tab to the observed candidate.
export interface VerdictLiveTrial {
  live?: LiveTargetStatus;
  nextModel?: ModelConnection;
  start?: LiveTrialStart;
  question?: LiveTrialQuestion;
  wordingUnread: boolean;
  // version is set for a result that isn't the open build's newest version,
  // and newest links that version for an earlier one.
  version?: LiveTrialVersion;
  newest?: { label: string; address: WorkspaceAddress };
  builderServices: readonly string[];
  checking: boolean;
  verified: boolean;
  pending: boolean;
  operation?: LiveTrialOperation;
  error?: string;
  notice?: string;
  messageUnconfirmed?: boolean;
  draft: LiveTrialDraft;
  onChangeDraft: (patch: Partial<LiveTrialDraft>) => void;
  onOpenChannel: () => void;
  onRecoverMessage: (opener: HTMLButtonElement) => void;
  onAsk: (text: string, service?: string) => Promise<boolean>;
  onStart: () => void;
  onCheckAgain: () => void;
  onStop: () => void;
  onAnswer: () => void;
  onCloseQuestion: () => void;
  onConfigure: (model: Operations["configure_model"]["request"]) => Promise<boolean>;
}

interface VerdictViewProps {
  replyRecovery?: VerdictReplyRecovery;
  address: VerdictAddress;
  request: WorkspaceRequest;
  result: VerificationReviewResult;
  evidenceResult?: VerificationReviewResult;
  history: BuildVerificationList;
  currentResult?: VerdictAddress;
  currentNotice?: WorkspaceVerdict;
  deferredProposals: ReadonlySet<string>;
  merged?: MergedBranch;
  branch?: string;
  branchCommit?: string;
  nextProposal?: WorkspaceAddress;
  buildAddress?: WorkspaceAddress;
  repairing?: boolean;
  previous?: PreviousVerifiedResult;
  liveTrial?: VerdictLiveTrial;
  replyDraftScope?: string;
  onNavigate: (address: WorkspaceAddress) => void;
  onMerge?: (review: MergeReview) => Promise<"stale" | "settled">;
  onCheckAgain?: () => void;
  offline: boolean;
  onSetAside?: (agreement: AgreedChangeSummary) => void;
  // availability is the workspace's action availability. While the workspace
  // reconnects, each decision keeps its place and focus and runs nothing.
  availability: WorkspaceActionAvailability;
  // pending is true while the person's own merge or check request is outstanding.
  pending: boolean;
  error?: string;
}

const reviewFindingLabels: Record<SkepticFinding["kind"], string> = {
  reviewed: "Reviewed",
  defect: "Design defect",
  dissent: "Design concern",
  needs_decision: "Decision requested",
};

// AgreementReview shows only evidence for an Agreement the selected run checked.
function AgreementReview({ evidence, agreementLabel, onNavigate }: {
  evidence: AgreementIndependentReview;
  agreementLabel: string | undefined;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const late = evidence.review_after_agreement;
  const lateFindings = late?.late_findings.filter((finding) => finding.kind !== "reviewed") ?? [];
  return (
    <div className="verification-agreement-review">
      {agreementLabel === undefined ? null : <h3><WorkspaceLink variant="accent" proposalLink
        address={agreementAddress(evidence.agreement)} onNavigate={onNavigate}>
        {agreementLabel}
      </WorkspaceLink></h3>}
      {late === undefined ? null : (
        <>
          {lateFindings.length === 0 ? null : <p className="verification-review-label">Reviewed after agreement</p>}
          <Ledger label="Review after agreement">
            {!late.reported ? (
              <LedgerRow icon="info"><p>Waiting for the review.</p></LedgerRow>
            ) : lateFindings.length === 0 ? (
              <LedgerRow icon="check" tone="ok"><p>The independent review finished after you agreed and reported no issues.</p></LedgerRow>
            ) : lateFindings.map((finding) => {
              const defect = finding.kind === "defect";
              return (
                <LedgerRow key={finding.id} icon={defect ? "warn" : "info"} tone={defect ? "warn" : undefined}>
                  <strong>{reviewFindingLabels[finding.kind]} · {finding.title}</strong>
                  {renderMessageMarkdown(finding.skeptic_view, { softBreak: "space" })}
                </LedgerRow>
              );
            })}
          </Ledger>
        </>
      )}
      {evidence.followup_defects.length === 0 ? null : (
        <>
          <p className="verification-review-label">Open design defects</p>
          <Ledger label="Open design defects">
            {evidence.followup_defects.map((finding) => (
              <LedgerRow key={finding.id} icon="warn" tone="warn">
                <strong>{finding.title}</strong>
                {renderMessageMarkdown(finding.skeptic_view, { softBreak: "space" })}
              </LedgerRow>
            ))}
          </Ledger>
        </>
      )}
    </div>
  );
}

// VerdictView renders the three-tab Validate stage (Overview, Try it live, Evidence & runs)
// and uses the server's observed approval state to label its merge action.
export function VerdictView({
  address, request, result, evidenceResult = result, history, currentResult, currentNotice, deferredProposals, merged, branch, branchCommit,
  nextProposal, buildAddress, repairing = false, previous, liveTrial, replyDraftScope,
  onNavigate, onMerge, onCheckAgain, onSetAside, offline, availability, pending, error, replyRecovery,
}: VerdictViewProps) {
  const [confirmPrevious, setConfirmPrevious] = useState<PreviousVerifiedResult>();
  const [reviewPane, setReviewPane] = useState<{runID: string; opener: HTMLElement}>();
  const destination = useRef<HTMLParagraphElement>(null);
  const reviewAction = useRef<HTMLButtonElement>(null);
  const reviewRunID = onMerge !== undefined ? result.run_id : previous?.runID;
  const offer = merged !== undefined || reviewRunID === undefined || branch === undefined || branchCommit === undefined
    ? undefined : { runID: reviewRunID, branch, head: branchCommit };
  const preparation = useMergeReview(request, offer, offline);
  const reviewOpener = !preparation.recorded && reviewPane?.runID === offer?.runID ? reviewPane?.opener : undefined;
  const review = preparation.review;
  const showDecision = merged === undefined && (onMerge !== undefined || previous !== undefined);
  const mergeRecovery = replyRecovery?.kind === "merge" ? replyRecovery : undefined;
  const verifyRecovery = replyRecovery?.kind === "verify" ? replyRecovery : undefined;
  const mergeNeedsCheck = mergeRecovery !== undefined && mergeRecovery.phase !== "missing";
  const replyTrigger = useRef<HTMLButtonElement | null>(null);
  const replyKind = replyRecovery?.kind;
  const replyPhase = replyRecovery?.phase;
  useLayoutEffect(() => {
    if (replyKind === undefined) {
      replyTrigger.current = null;
      return;
    }
    const active = document.activeElement;
    const trigger = `[data-verdict-reply-trigger="${replyKind}"]`;
    const check = `[data-verdict-reply-check="${replyKind}"]`;
    if (replyPhase === "missing") {
      if (active === document.body || active?.matches(check)) {
        const previous = replyTrigger.current;
        const next = previous?.isConnected && previous.closest("dialog:not([open])") === null
          ? previous : document.querySelector<HTMLButtonElement>(`main[data-view="verdict"] ${trigger}`);
        next?.focus({ preventScroll: true });
      }
    } else if (active === document.body || active?.matches(trigger)) {
      if (active?.matches(trigger)) replyTrigger.current = active.closest<HTMLButtonElement>(trigger);
      document.querySelector<HTMLButtonElement>(check)?.focus({ preventScroll: true });
    }
  }, [replyKind, replyPhase]);
  // A merge waits, keeping focus, until the destination comparison is ready,
  // and is unavailable only while that comparison is blocked.
  const mergeControl = {
    availability, busy: pending && replyRecovery === undefined, disabled: preparation.message !== undefined,
    "aria-disabled": review === undefined || mergeNeedsCheck || undefined,
    "data-verdict-reply-trigger": "merge",
  };
  const preparingDestination = preparation.loading && reviewOpener === undefined;
  const reload = React.useContext(WorkspaceReloadContext);
  // The merge on offer can be for an earlier run than the one on this page.
  const offersEarlier = offer !== undefined && offer.runID !== result.run_id;
  const destinationStatus = offline
    ? reload === undefined ? "Reconnect to check the merge destination." : "The merge destination is unavailable."
    // The open comparison explains the refusal, so the card only names it.
    : preparation.conflict && reviewOpener !== undefined
      ? offersEarlier ? "Highbay can't merge the last verified result." : "Highbay can't merge this result."
      : preparation.message ?? "The merge destination is unavailable.";
  const previousReview = confirmPrevious?.runID === offer?.runID ? confirmPrevious : undefined;

  // During preparation the opener may disappear, so return to the destination text.
  function closeReview() {
    setReviewPane(undefined);
    if (preparation.loading) window.requestAnimationFrame(() => {
      if (document.activeElement === document.body) {
        (reviewAction.current ?? destination.current)?.focus({ preventScroll: true });
      }
    });
  }

  async function applyReview(merge: ((prepared: MergeReview) => Promise<"stale" | "settled">) | undefined) {
    if (merge === undefined || review === undefined) return;
    if (await merge(review) === "stale") preparation.invalidate();
  }
  const activeTab: VerdictTab = address.tab ?? "overview";
  const motionKey = activeTab + (address.evidenceRunID ?? "");
  const verdictBase: VerdictAddress = { kind: "verdict", id: address.id, runID: result.run_id };
  const tryAddress: VerdictAddress = { ...verdictBase, tab: "try" };
  const evidenceAddress: VerdictAddress = { ...verdictBase, tab: "evidence" };
  // When Highbay can't merge a result, the person may need its exact commits.
  // Highbay's reason says what they can do with them. The link says which
  // result it opens, so a failed result is never taken for the earlier one
  // that passed.
  const conflictEvidence = offer === undefined || !preparation.conflict ? undefined : (
    <div className="merge-review-commits">
      <p>
        To find the commits this check used, open the result and choose Copy
        technical details.
      </p>
      <WorkspaceLink variant="accent"
        address={offersEarlier ? { ...evidenceAddress, evidenceRunID: offer.runID } : evidenceAddress}
        onNavigate={(next) => {
          setReviewPane(undefined);
          onNavigate(next);
        }}>
        {offersEarlier ? "View the last verified result" : "View this result"}
      </WorkspaceLink>
    </div>
  );

  const { approval, story_context: story } = result.review;
  const passed = verificationPassed(result);
  // A suite with missing required tests cannot approve the build. When its
  // declared checks also failed, Builders repair those first. Validate does
  // not read which suite the build uses, so it promises no Tester work.
  const missingCount = result.state.type === "completed" ? result.state.value.missing_required_tests.length : 0;
  const missingTests = result.state.type !== "completed" || missingCount === 0 ? undefined : {
    label: `the ${missingTestsNoun(missingCount)}`,
    afterRepair: !result.state.value.report.passed,
  };
  const environment = result.state.type === "completed" ? result.state.value.environment : undefined;
  const environmentNote = environment === "scripted-model"
    ? "These tests used scripted model replies. A live trial can show how the configured model responds."
    : environment === "sim" || environment === "simulation" || environment === "test"
      ? "These tests used simulated dependencies. Real dependencies can respond differently."
      : undefined;
  const approvalSaved = approval.state === "recorded" || approval.state === "unverified";
  const checksOnly = passed && story.state === "recorded" && story.checked_services.length > 0 && story.changed_flow_keys.length === 0;
  const running = result.state.type === "running" && merged === undefined ? result.state.value : undefined;
  const heading = merged !== undefined ? `Merged into ${merged.branch}`
    : preparation.recorded ? "Merge recorded"
    : running !== undefined ? "Checking your build"
      : approvalSaved ? onMerge === undefined ? "Approval on record" : "Approved. Merge pending."
        : checksOnly ? "Existing checks and tests passed" : verificationHeading(result);

  const showTryTab = liveTrial !== undefined || activeTab === "try";
  const tabs: { id: VerdictTab; label: string; target: VerdictAddress }[] = [
    { id: "overview", label: "Overview", target: verdictBase },
  ];
  if (showTryTab) {
    tabs.push({ id: "try", label: "Try it live", target: tryAddress });
  }
  tabs.push({ id: "evidence", label: "Evidence & runs", target: evidenceAddress });

  const agreedFlows = verificationAgreedFlows(result);
  const hasMappedFlows = agreedFlows.length > 0 && story.state === "recorded" && story.mapping.state === "mapped";
  const additionalScenarios = hasMappedFlows
    ? verificationAdditionalScenarios(story.changed_flow_keys, verificationFlows(result)) : [];
  const flowQualifiers = flowTitleQualifiers(agreedFlows, (flow) => flow.flowKey);
  const checkedServices = story.state === "recorded" ? story.checked_services : [];
  const earlierFailures = verificationEarlierFailures(result, history);
  const blocking = currentNotice?.blocking_defect_proposal;
  const enhancement = currentNotice?.waiting_enhancement;
  const waiting = blocking ?? (enhancement !== undefined && !deferredProposals.has(changeRevisionKey(enhancement))
    ? enhancement : undefined);
  const update: WorkspaceAddress | undefined = waiting === undefined ? undefined : {
    kind: "change", id: waiting.change_id, proposal: { revision: waiting.request_revision },
  };
  const agreements = merged?.merged_agreements ?? result.agreements;
  const agreementTitles = result.agreements.map(({ summary }) => summary.trim().replace(/\s+/g, " "));
  const agreementTitleCounts = new Map<string, number>();
  for (const title of agreementTitles) {
    agreementTitleCounts.set(title, (agreementTitleCounts.get(title) ?? 0) + 1);
  }
  const agreementLabels = new Map(result.agreements.map((agreement, index) => [
    changeRevisionKey(agreement),
    agreementTitleCounts.get(agreementTitles[index]) === 1 ? agreement.summary
      : `${agreement.summary} · Agreement ${index + 1} of ${result.agreements.length}`,
  ]));
  const checksSummary = !checksOnly || story.state !== "recorded" ? null : (
    <section className="verification-record">
      <h2 className="stage-eyebrow">What ran and passed</h2>
      {result.state.type === "completed" && result.state.value.report.counts.passed > 1 ? (
        <p className="overview-status">{result.state.value.report.counts.passed} scenarios passed</p>
      ) : null}
      <Ledger label="Checked services">
        {story.checked_services.map((service) => (
          <LedgerRow key={service} icon="check" tone="ok">{service} checks and tests</LedgerRow>
        ))}
      </Ledger>
      <VerificationGroups result={result} onNavigate={onNavigate} preview={{ kind: "inline" }} />
    </section>
  );

  const tabBar = (
    <header className="verdict-header">
      <div className="verdict-title-row">
        <h1>{heading}</h1>
        {merged === undefined && result.state.type === "completed" ? (
          <Badge variant="outline">
            {formatVerificationEnvironment(result.state.value.environment)}
          </Badge>
        ) : null}
      </div>
      <nav className="verdict-tabs" aria-label="Validate sections">
        {tabs.map((tab) => (
          <WorkspaceLink
            key={tab.id}
            address={tab.target}
            current={activeTab === tab.id}
            onNavigate={onNavigate}
          >
            {tab.label}
          </WorkspaceLink>
        ))}
      </nav>
    </header>
  );

  if (activeTab === "evidence") {
    return (
      <WorkspaceStage layout="wide" view="verdict" motionKey={motionKey}>
        {tabBar}
        {replyRecovery === undefined ? null : <VerdictReplyNotice {...replyRecovery} />}
        <VerificationEvidencePanel
          address={address}
          result={evidenceResult}
          originRunID={result.run_id}
          history={history}
          currentResult={currentResult}
          replyDraftScope={replyDraftScope}
          onNavigate={onNavigate}
          onCheckAgain={onCheckAgain}
          availability={availability}
          pending={pending && replyRecovery === undefined}
          replyPhase={verifyRecovery?.phase}
          error={error}
        />
      </WorkspaceStage>
    );
  }

  if (activeTab === "try") {
    return (
      <WorkspaceStage layout="wide" view="verdict" motionKey={motionKey}>
        {tabBar}
        {liveTrial === undefined ? (
          <section className="surface-card">
            <p>Try it live is available after verification passes.</p>
            <div className="workspace-actions">
              <WorkspaceLink variant="accent" address={verdictBase} onNavigate={onNavigate}>
                Back to Overview
              </WorkspaceLink>
            </div>
          </section>
        ) : (
          <LiveTrialPanel
            key={result.app_id}
            appID={result.app_id}
            live={liveTrial.live}
            nextModel={liveTrial.nextModel}
            start={liveTrial.start}
            question={liveTrial.question}
            wordingUnread={liveTrial.wordingUnread}
            version={liveTrial.version}
            newest={liveTrial.newest === undefined ? undefined : (
              <WorkspaceLink variant="accent" address={liveTrial.newest.address} onNavigate={onNavigate}>
                {liveTrial.newest.label}
              </WorkspaceLink>
            )}
            operatorTests={result.test_source.source === "evaluator"}
            builderServices={liveTrial.builderServices}
            checking={liveTrial.checking}
            verified={liveTrial.verified}
            pending={liveTrial.pending}
            operation={liveTrial.operation}
            error={liveTrial.error}
            notice={liveTrial.notice}
            messageUnconfirmed={liveTrial.messageUnconfirmed}
            draft={liveTrial.draft}
            onChangeDraft={liveTrial.onChangeDraft}
            onOpenChannel={liveTrial.onOpenChannel}
            onRecoverMessage={liveTrial.onRecoverMessage}
            onAsk={liveTrial.onAsk}
            onStart={liveTrial.onStart}
            onCheckAgain={liveTrial.onCheckAgain}
            onStop={liveTrial.onStop}
            onAnswer={liveTrial.onAnswer}
            onCloseQuestion={liveTrial.onCloseQuestion}
            onConfigure={liveTrial.onConfigure}
          />
        )}
      </WorkspaceStage>
    );
  }

  if (running !== undefined) {
    const earlier = history.runs.find(run => run.target_id === result.target_id &&
      run.run_id !== result.run_id && run.state.type !== "running" &&
      run.agreements.some(agreement => agreement.change_id === address.id));
    const checklist = verificationChecklist(running.progress);
    const failedScenarios = earlier?.state.type === "completed" && earlier.state.value.report.counts.failed > 0;
    return (
      <WorkspaceStage layout="split" view="verdict" motionKey={motionKey}>
        <div className="verdict-split-header">{tabBar}</div>
        <StageLead>
          <section className="verification-progress-card surface-card" aria-label="Current check">
            <span className="highbay-visually-hidden" role="status">{checklist.currentLabel}</span>
            <ProgressChecklist steps={checklist.steps} currentMark={offline ? "held" : "working"} />
          </section>
          {earlier === undefined ? null : (
            <section className="verification-record" aria-label="Previous run">
              <h2 className="stage-eyebrow">Previous run</h2>
              <div className="verification-previous-card surface-card" data-failed={failedScenarios || undefined}>
                <div>
                  <strong>{verificationHeading(earlier)}</strong>
                  <time dateTime={earlier.accepted_at}>{verificationTime(earlier.accepted_at)}</time>
                </div>
                <WorkspaceLink variant="quiet" address={{ ...evidenceAddress, evidenceRunID: earlier.run_id }} onNavigate={onNavigate}>
                  {failedScenarios ? "See the failures" : "See previous evidence"} <Icon name="arrow" />
                </WorkspaceLink>
              </div>
            </section>
          )}
        </StageLead>
        <StageRail>
          <BuildScopeCard
            requests={result.agreements.map(agreement => ({
              id: changeRevisionKey(agreement), title: agreement.summary, address: agreementAddress(agreement),
            }))}
            onNavigate={onNavigate}
          />
        </StageRail>
      </WorkspaceStage>
    );
  }

  return (
    <WorkspaceStage layout="split" view="verdict" motionKey={motionKey}
      proposalReadingKey={workspaceURL({ ...address, runID: result.run_id })}>
      <div className="verdict-split-header">
        {tabBar}
      </div>
      <StageLead>
        {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
        {replyRecovery === undefined || mergeRecovery !== undefined && (showDecision || reviewOpener !== undefined) ? null
          : <VerdictReplyNotice {...replyRecovery} />}
        {merged !== undefined ? (
          <>
            <div className="surface-card">
              <p>Commit <code>{merged.head_commit.slice(0, 8)}</code></p>
              {checksSummary ?? (result.state.type === "completed" ? (
                <p className="overview-status">
                  {verificationHeading(result)} · {formatVerificationEnvironment(result.state.value.environment)}
                </p>
              ) : null)}
            </div>
            <div className="workspace-actions">
              {nextProposal !== undefined ? (
                <WorkspaceLink variant="primary" address={nextProposal} onNavigate={onNavigate}>
                  Review the next proposal
                </WorkspaceLink>
              ) : (
                <WorkspaceLink variant="primary" address={{ kind: "project" }} onNavigate={onNavigate}>
                  Back to project
                </WorkspaceLink>
              )}
              {merged.design_doc_path === undefined ? null : (
                <WorkspaceLink
                  variant="quiet"
                  address={{ kind: "project-design", design: { kind: "document", file: merged.design_doc_path, section: "review-and-verification" } }}
                  onNavigate={onNavigate}
                >
                  Read merged design doc <Icon name="arrow" />
                </WorkspaceLink>
              )}
            </div>
          </>
        ) : (
          <>
            {result.state.type === "not_completed" ? <p role="status">{result.state.value.summary}</p> : null}
            {approvalSaved ? (
              <>
                {approval.state === "unverified"
                  ? <p role="alert" className="workspace-error">{approval.reason}</p>
                  : onMerge === undefined ? null : <p>Your approval is saved.</p>}
              </>
            ) : (
              <>
                {earlierFailures.length === 0 ? null : (
                  <p className="verdict-repaired-note" role="status">
                    <span>
                      {earlierFailures.length === 1
                        ? "1 earlier failed attempt on this build was repaired."
                        : `${earlierFailures.length} earlier failed attempts on this build were repaired.`}
                    </span>
                    <WorkspaceLink
                      variant="accent"
                      address={{ ...verdictBase, tab: "evidence", evidenceRunID: earlierFailures[0].run_id }}
                      onNavigate={onNavigate}
                    >
                      Inspect earlier run <Icon name="chevron" />
                    </WorkspaceLink>
                  </p>
                )}
                {history.unreadable_holds_approval ? (
                  <p className="verdict-unreadable-note" role="status">
                    <span>The latest verification run couldn't be read. Check again before you approve.</span>
                    {onCheckAgain === undefined ? null : (
                      <CheckAgainButton onCheckAgain={onCheckAgain} availability={availability} pending={pending && replyRecovery === undefined}
                        replyPhase={verifyRecovery?.phase}
                        currentRunID={currentResult?.runID} resultRunID={result.run_id} />
                    )}
                  </p>
                ) : null}

                {agreedFlows.length > 0 ? (
                  <section className="verification-record" aria-label="Agreed flows verified">
                    <h2 className="stage-eyebrow">Agreed flows</h2>
                    <Ledger label="Agreed flows">
                      {agreedFlows.map((flow) => (
                        <LedgerRow
                          key={flow.key}
                          icon={flow.status === "passed" ? "check" : flow.status === "failed" ? "close" : "info"}
                          tone={flow.status === "passed" ? "ok" : flow.status === "failed" ? "danger" : undefined}
                        >
                          <div className="verdict-flow-row">
                            <div className="verdict-flow-head">
                              <span className="verdict-flow-title">
                                <WorkspaceLink address={flow.address} onNavigate={onNavigate}
                                  label={flowQualifiers.has(flow) ? `${flow.title} · ${flowQualifiers.get(flow)}` : undefined}>
                                  {flow.title}
                                </WorkspaceLink>
                                {flowQualifiers.has(flow) ? (
                                  <span className="verdict-flow-story">{flowQualifiers.get(flow)}</span>
                                ) : null}
                                {flow.changed ? null : <span className="verdict-flow-story">Unchanged</span>}
                              </span>
                              <Badge
                                variant={flow.status === "passed" ? "success" : flow.status === "failed" ? "destructive" : "outline"}
                              >
                                {flow.summary}
                              </Badge>
                            </div>
                            {flow.explanation === undefined ? null : (
                              <p className="verdict-flow-detail">{flow.explanation}</p>
                            )}
                          </div>
                        </LedgerRow>
                      ))}
                    </Ledger>
                  </section>
                ) : null}

                {additionalScenarios.length === 0 ? null : (
                  <Ledger label="Additional scenarios">
                    {additionalScenarios.map((group) => (
                      <LedgerRow
                        key={group.kind}
                        icon={group.status === "passed" ? "check" : group.status === "failed" ? "close" : "info"}
                        tone={group.status === "passed" ? "ok" : group.status === "failed" ? "danger" : undefined}
                      >
                        <div className="verdict-flow-head">
                          <span className="verdict-flow-title">
                            <strong>{group.title}</strong>
                            {group.kind === "unchanged" ? <span className="verdict-flow-story">Unchanged</span> : null}
                          </span>
                          <Badge variant={group.status === "passed" ? "success" : group.status === "failed" ? "destructive" : "outline"}>
                            {group.summary}
                          </Badge>
                        </div>
                      </LedgerRow>
                    ))}
                  </Ledger>
                )}

                {checkedServices.length > 0 && !checksOnly ? (
                  <section className="verification-record" aria-label="Changed services">
                    <h2 className="stage-eyebrow">Services checked</h2>
                    <ul className="verdict-services-list">
                      {checkedServices.map((service) => (
                        <li key={service}><Badge variant="outline">{service}</Badge></li>
                      ))}
                    </ul>
                  </section>
                ) : null}

                {checksSummary !== null ? (
                  <>
                    <p className="stage-subtitle">
                      Highbay ran the existing package and scenario suites on this build. No new test cases were added.
                    </p>
                    {checksSummary}
                  </>
                ) : hasMappedFlows ? null : (
                  <VerificationGroups result={result} onNavigate={onNavigate} preview={{
                    kind: "section",
                    heading: agreedFlows.length > 0 ? undefined : <h2 className="stage-eyebrow">Scenarios</h2>,
                  }} />
                )}

                {environmentNote !== undefined || checksOnly ? (
                  <section className="verification-record">
                    <h2 className="stage-eyebrow">What is still uncertain</h2>
                    <Ledger label="What is still uncertain">
                      {environmentNote !== undefined ? (
                        <LedgerRow icon="info"><p>{environmentNote}</p></LedgerRow>
                      ) : null}
                      {checksOnly ? (
                        <LedgerRow icon="info">
                          <p>“No change to what users see” is the Architect’s assessment. The passing results apply only to the cases the existing tests cover.</p>
                        </LedgerRow>
                      ) : null}
                    </Ledger>
                  </section>
                ) : null}
              </>
            )}

            {result.review.independent_reviews.length === 0 ? null : (
              <section className="verification-independent-review" aria-labelledby="independent-review-title">
                <h2 id="independent-review-title">Independent review</h2>
                {result.review.independent_reviews.map((evidence) => {
                  const key = changeRevisionKey(evidence.agreement);
                  return (
                    <AgreementReview key={key} evidence={evidence} onNavigate={onNavigate}
                      agreementLabel={result.agreements.length > 1 ? agreementLabels.get(key) ?? evidence.agreement.summary : undefined} />
                  );
                })}
              </section>
            )}

            {approval.state === "blocked" && passed && (blocking === undefined || update === undefined)
              ? <p role="status">{approval.reason}</p> : null}

            {update === undefined ? null : blocking !== undefined ? (
              <section className="verification-update">
                {approval.state !== "blocked" ? null : <p role="status">{approval.reason}</p>}
                <WorkspaceLink variant="accent" address={update} onNavigate={onNavigate}>Review required fix</WorkspaceLink>
              </section>
            ) : (
              <section className="verification-update">
                <div className="section-heading">
                  <h2>An update is waiting</h2>
                  <WorkspaceLink variant="accent" address={update} onNavigate={onNavigate}>Read the update</WorkspaceLink>
                </div>
                {onMerge === undefined ? null : <p>You can merge this result while the update waits for review.</p>}
              </section>
            )}
          </>
        )}
      </StageLead>
      <StageRail>
        {!showDecision ? null : (
          <section
            className="verdict-decide surface-card"
            data-primary-decision={onMerge !== undefined || previous !== undefined || undefined}
            aria-label="Decision"
          >
            <p className="verification-destination" data-refused={preparation.conflict || undefined} ref={destination} tabIndex={-1}>
              {preparation.loading ? (
                <span role={reviewOpener === undefined ? "status" : undefined}>
                  Preparing the merge comparison…
                </span>
              ) : review === undefined ? (
                <span role={reviewOpener === undefined ? "status" : undefined}>{destinationStatus}</span>
              ) : (
                <>
                  {onMerge === undefined ? "Merges the earlier verified result into " : "Merges this result into "}
                  <code>{review.destination.branch}</code> at <code>{review.destination.head_commit.slice(0, 8)}</code>.
                </>
              )}
              {offer === undefined || preparingDestination || preparation.recorded
                || (preparation.needsReload && reviewOpener === undefined) ? null : (
                <>
                  {" "}
                  <LinkButton ref={reviewAction} variant="text" disabled={offline} aria-expanded={reviewOpener !== undefined}
                    onClick={(event) => {
                      if (reviewOpener !== undefined) {
                        closeReview();
                        return;
                      }
                      setReviewPane({ runID: offer.runID, opener: event.currentTarget });
                      if (review === undefined) preparation.refresh();
                    }}>
                    {reviewOpener === undefined && preparation.message !== undefined ? "Retry comparison" : "Review changes"}
                  </LinkButton>
                </>
              )}
              {review === undefined ? null : <small>Merging deploys nothing.</small>}
            </p>
            {reviewOpener === undefined ? conflictEvidence : null}
            {mergeRecovery === undefined || reviewOpener !== undefined ? null : <VerdictReplyNotice {...mergeRecovery} />}
            {preparation.recorded ? null : <div className="verdict-decide-actions">
              {onMerge === undefined ? null : (
                <WorkspaceWriteButton variant={mergeNeedsCheck ? "secondary" : "primary"} {...mergeControl} onClick={() => void applyReview(onMerge)}>
                  {pending && replyRecovery === undefined ? "Merging…" : approvalSaved ? "Merge" : "Approve and merge"}
                </WorkspaceWriteButton>
              )}
              {onMerge === undefined || review === undefined ? null : (
                <span className="verdict-merge-destination">
                  into <code>{review.destination.branch}</code>
                  {preparation.fileCount === undefined ? null :
                    ` · ${preparation.fileCount} changed ${preparation.fileCount === 1 ? "file" : "files"}`}
                </span>
              )}
              {previous === undefined ? null : (
                <WorkspaceWriteButton variant="secondary" {...mergeControl} onClick={() => setConfirmPrevious(previous)}>
                  Merge last verified result
                </WorkspaceWriteButton>
              )}
            </div>}
          </section>
        )}
        <div className="section-heading">
          <h2 className="stage-eyebrow">
            {repairing ? "What happens next" : agreements.length === 1 ? "What you agreed to" : "Included in this result"}
          </h2>
          {merged !== undefined || buildAddress === undefined || onMerge !== undefined ? null : (
            <WorkspaceLink variant="accent" address={buildAddress} onNavigate={onNavigate}>
              Open current build <Icon name="arrow" />
            </WorkspaceLink>
          )}
        </div>
        {repairing ? (
          <ul className="verdict-next-steps" aria-label="What happens next">
            {missingTests === undefined ? (
              <>
                <li>Builders repair the failing services.</li>
                <li>{result.state.type === "completed" && result.state.value.report.counts.required > 1
                  ? `Highbay re-runs all ${result.state.value.report.counts.required} scenarios.`
                  : "Highbay runs verification again."}</li>
              </>
            ) : missingTests.afterRepair ? (
              <>
                <li>Builders repair the failing services.</li>
                <li>After these checks pass, approval still requires {missingTests.label}.</li>
              </>
            ) : (
              <>
                <li>Highbay keeps the checked service work on this build.</li>
                <li>Approval requires {missingTests.label}.</li>
              </>
            )}
            <li>This failed result stays on record for comparison.</li>
          </ul>
        ) : null}
        <div className="verification-agreements" data-separated={repairing || undefined}>
          <ul>
            {agreements.map((agreement) => {
              const key = changeRevisionKey(agreement);
              const label = agreementLabels.get(key) ?? agreement.summary;
              return (
                <li key={key}>
                  <WorkspaceLink variant="accent" proposalLink address={agreementAddress(agreement)} onNavigate={onNavigate}>{label}</WorkspaceLink>
                  {onSetAside === undefined ? null : (
                    <Button
                      variant="ghost"
                      availability={availability}
                      aria-disabled={pending || undefined}
                      aria-label={`Set aside ${label}`}
                      onClick={() => onSetAside(agreement)}
                    >
                      Set aside
                    </Button>
                  )}
                </li>
              );
            })}
          </ul>
          <p className="verdict-stamp">Check started {verificationTime(result.accepted_at)}</p>
        </div>
      </StageRail>
      {offer === undefined || reviewOpener === undefined ? null : (
        <MergeReviewPane runID={offer.runID} earlier={onMerge === undefined} review={review} request={request}
          loading={preparation.loading} message={preparation.message} evidence={conflictEvidence} opener={reviewOpener}
          replyRecovery={mergeRecovery}
          onClose={closeReview} onRefresh={preparation.refresh} onStale={preparation.invalidate} />
      )}
      <ModalDialog
        id="verification-merge-earlier"
        open={previousReview !== undefined}
        title={confirmPrevious === undefined
          ? "Merge the last verified result?"
          : `Merge the verified result for ${new Intl.ListFormat("en").format(confirmPrevious.agreements.map((item) => `“${item.summary}”`))}?`}
        availability={availability}
        onClose={() => setConfirmPrevious(undefined)}
        footer={
          <>
            <Button variant="secondary" onClick={() => setConfirmPrevious(undefined)}>Cancel</Button>
            <WorkspaceWriteButton variant="primary" {...mergeControl} onClick={() => {
              const merge = previousReview?.merge;
              setConfirmPrevious(undefined);
              void applyReview(merge);
            }}>Merge verified result</WorkspaceWriteButton>
          </>
        }
      >
        {confirmPrevious === undefined ? null : (
          <>
            <p>
              {review === undefined ? "Review the new destination before merging."
                : <>Merges the verified result into <code>{review.destination.branch}</code> at <code>{review.destination.head_commit.slice(0, 8)}</code>.</>}
              {" "}Highbay refreshes the newer requests against the merged project before building them.
            </p>
            <ul>
              {confirmPrevious.agreements.map((agreement) => (
                <li key={JSON.stringify([agreement.change_id, agreement.request_revision])}>
                  {agreement.summary}
                </li>
              ))}
            </ul>
          </>
        )}
      </ModalDialog>
    </WorkspaceStage>
  );
}
