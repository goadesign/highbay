// results-merge-section.tsx renders the dedicated Building workspace once a
// Change Card is agreed: 4-step milestone progress bar, plain-English remaining
// work summary, live Tester & Builder cards with direct Message steering,
// intuitive Stop build / Restart build controls, verification results, live
// preview settings, and the combined "Approve & Merge into <branch>" bar.

import React, { useState } from "react";
import type {
  ArchitecturePreviewResult,
  ChangeBuild,
  ChangeCardResult,
  ChangeList,
  ConfigureModelPayload,
  LiveTargetStatus,
  ModelConnection,
  SendTeamMessagePayload,
  TeamConversation,
  TeamSnapshot,
  TestFindings,
  VerificationReviewResult,
  VerificationStatusResult,
} from "../types";
import { formatStudioMessageText } from "./conversation";
import { ModalDialog } from "./modal-dialog";
import {
  StudioRole,
  changeShortTitle,
  describeRoleAttention,
  isUserVisibleTeamMessage,
} from "./role-labels";
import { Alert, Badge, Button } from "./shadcn";

type ComposerContext = NonNullable<SendTeamMessagePayload["context"]>;

// ResultsMergeSectionProps supplies the confirmed Change Card's build,
// verification runs, live target, and merge actions.
export interface ResultsMergeSectionProps {
  card: ChangeCardResult;
  changeList: ChangeList | null;
  changeBuild: ChangeBuild | null;
  testFindings: TestFindings | null;
  findingsLoading: boolean;
  verifications: readonly VerificationStatusResult[];
  selectedRunId: string | null;
  reviewsByRunId: ReadonlyMap<string, VerificationReviewResult>;
  reviewLoadingRunIds: ReadonlySet<string>;
  staleReviewRunIds: ReadonlySet<string>;
  reviewErrorsByRunId: ReadonlyMap<string, string>;
  architecture: ArchitecturePreviewResult | null;
  liveTarget: LiveTargetStatus | null;
  modelConnection: ModelConnection | null;
  teamSnapshot: TeamSnapshot | null;
  teamConversation: TeamConversation | null;
  primaryAction:
    | "approve_and_merge"
    | "retry_merge"
    | "queue_build"
    | "resume_builds"
    | "ask_refresh_drop"
    | null;
  queueBusy: boolean;
  pauseBusy: boolean;
  dropBusy: boolean;
  rebuildBusy: boolean;
  mergeBusy: boolean;
  liveTargetBusy: boolean;
  modelBusy: boolean;
  buildError: string | null;
  mergeError: string | null;
  liveTargetError: string | null;
  approvalObservationCurrent: boolean;
  connectionOutage: boolean;
  pendingApprovalRead: boolean;
  disabled: boolean;
  onDismissBuildError?: () => void;
  onSetBuildQueue: (changeIds: string[]) => void;
  onToggleBuildPaused: () => void;
  onStartBuildNow: () => void;
  onRetryBuildSetup: (startedAt: string) => void;
  onRebuild: (
    startedAt: string,
    takingState: "building" | "passed" | "merged",
  ) => void;
  onStartIdleWorkers: () => void;
  onOpenAgentSettings: () => void;
  onRefreshBuild: () => void;
  onRefreshRunReview: (runId: string) => void;
  onDropBuild: (startedAt: string) => void;
  onLoadTestFindings: () => void;
  onSelectRunId: (runId: string) => void;
  onApproveAndMerge: (
    candidateCommit: string,
    reportDigest: string,
    targetBranch: string,
  ) => void;
  onRetryMerge: (
    candidateCommit: string,
    reportDigest: string,
    targetBranch: string,
  ) => void;
  onStopLiveTarget: () => void;
  onConfigureModel: (payload: ConfigureModelPayload) => void;
  onOpenRoleTerminal: (role: StudioRole, invoker: HTMLElement | null) => void;
  onMessageRole: (role: StudioRole) => void;
  onOpenPlanTab?: (openArchitecture?: boolean) => void;
  onQuoteToArchitect: (text: string, context: ComposerContext | null) => void;
}

type StartedBuildInfo = Extract<ChangeBuild["build"], { state: "started" }>;

// findingsMatchStartedBuild verifies all six identity fields on TestFindings
// before rendering findings under the active Tester verdict.
export function findingsMatchStartedBuild(
  changeId: string,
  started: StartedBuildInfo,
  findings: TestFindings | null,
): TestFindings | null {
  if (findings === null || started.test_writer.tests.state !== "needs_changes") {
    return null;
  }
  if (
    findings.change_id !== changeId ||
    findings.request_revision !== started.request_revision ||
    findings.started_at !== started.started_at ||
    findings.report !== started.test_writer.report ||
    findings.checked_at !== started.test_writer.tests.checked_at ||
    findings.findings.length !== started.test_writer.tests.finding_count
  ) {
    return null;
  }
  return findings;
}

// parseRFC3339Nanos parses an RFC3339 / RFC3339Nano timestamp into exact UTC
// epoch nanoseconds so sub-millisecond build and verification timestamps compare
// without Date.parse millisecond truncation.
function parseRFC3339Nanos(ts: string): bigint | null {
  const match =
    /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/i.exec(
      ts
    );
  if (match === null) {
    const fallbackMs = Date.parse(ts);
    return Number.isFinite(fallbackMs) ? BigInt(fallbackMs) * 1_000_000n : null;
  }
  const secMs = Date.parse(match[1] + match[3]);
  if (!Number.isFinite(secMs)) {
    return null;
  }
  const fracNanos = BigInt((match[2] ?? "").padEnd(9, "0"));
  return (BigInt(secMs) / 1000n) * 1_000_000_000n + fracNanos;
}

// isRunForActiveBuild reports whether run belongs to the active started build's
// revision, start timestamp, and current test inputs (matching controlplane
// verificationInputsCurrent and project_status.go).
export function isRunForActiveBuild(
  run: VerificationStatusResult,
  started: StartedBuildInfo,
): boolean {
  if (!run.inputs_current || run.request_revision !== started.request_revision) {
    return false;
  }
  const acceptedNs = parseRFC3339Nanos(run.accepted_at);
  const startedNs = parseRFC3339Nanos(started.started_at);
  if (acceptedNs === null || startedNs === null || acceptedNs < startedNs) {
    return false;
  }
  if (started.test_writer.tests.state === "accepted") {
    return (
      run.test_source.source === "written_tests" &&
      run.test_source.commit === started.test_writer.tests.commit
    );
  }
  if (started.test_writer.tests.state === "not_used") {
    return run.test_source.source === "evaluator";
  }
  return false;
}

// ResultsMergeSection renders everything after Agreement on the same Change page.
export function ResultsMergeSection(props: ResultsMergeSectionProps) {
  const {
    card,
    changeList,
    changeBuild,
    testFindings,
    findingsLoading,
    verifications,
    selectedRunId,
    reviewsByRunId,
    reviewLoadingRunIds,
    staleReviewRunIds,
    reviewErrorsByRunId,
    architecture,
    liveTarget,
    modelConnection,
    teamSnapshot,
    teamConversation,
    primaryAction,
    queueBusy,
    pauseBusy,
    dropBusy,
    rebuildBusy,
    mergeBusy,
    liveTargetBusy,
    modelBusy,
    buildError,
    mergeError,
    liveTargetError,
    approvalObservationCurrent,
    connectionOutage,
    pendingApprovalRead,
    disabled,
    onDismissBuildError,
    onSetBuildQueue,
    onToggleBuildPaused,
    onStartBuildNow,
    onRetryBuildSetup,
    onRebuild,
    onStartIdleWorkers,
    onOpenAgentSettings,
    onRefreshBuild,
    onRefreshRunReview,
    onDropBuild,
    onLoadTestFindings,
    onSelectRunId,
    onApproveAndMerge,
    onRetryMerge,
    onStopLiveTarget,
    onConfigureModel,
    onOpenRoleTerminal,
    onMessageRole,
    onOpenPlanTab,
    onQuoteToArchitect,
  } = props;

  const [showFailingOnly, setShowFailingOnly] = useState(false);
  const [confirmDropTarget, setConfirmDropTarget] = useState<{
    changeId: string;
    startedAt: string;
  } | null>(null);
  const [confirmRebuildTarget, setConfirmRebuildTarget] = useState<{
    changeId: string;
    startedAt: string;
    requestRevision: string;
    takingState: "building" | "passed" | "merged";
  } | null>(null);
  const [providerInput, setProviderInput] = useState<"anthropic" | "openai">("anthropic");
  const [modelInput, setModelInput] = useState("");
  const [gatewayInput, setGatewayInput] = useState("");
  const [modelMode, setModelMode] = useState<"direct" | "gateway">("direct");

  if (card.status !== "confirmed") {
    return null;
  }

  const queueIds = changeList?.build_queue.map((q) => q.change_id) ?? [];
  const queueIdx = queueIds.indexOf(card.change_id);
  const queueEntry =
    queueIdx >= 0 ? changeList?.build_queue[queueIdx] : undefined;
  const started =
    changeBuild?.build.state === "started" ? changeBuild.build : null;
  const taking = started?.taking ?? null;
  const targetBranch = changeList?.target_branch;

  const rolesByKey = new Map((teamSnapshot?.roles ?? []).map((r) => [r.role, r]));
  const builderRole = rolesByKey.get("builder");
  const testerRole = rolesByKey.get("test_writer");

  const activeRun =
    (selectedRunId !== null
      ? verifications.find((r) => r.run_id === selectedRunId)
      : undefined) ?? verifications[0] ?? null;

  const selectedReview =
    activeRun !== null ? reviewsByRunId.get(activeRun.run_id) ?? null : null;
  const selectedBinariesDir =
    selectedReview?.candidate_binaries_dir ?? activeRun?.candidate_binaries_dir;
  const selectedTestSource =
    selectedReview?.test_source ?? activeRun?.test_source ?? null;
  const selectedStoryContext = selectedReview?.review.story_context ?? null;
  const recordedRunCoverage =
    selectedStoryContext?.state === "recorded" &&
    selectedStoryContext.test_coverage.state === "recorded"
      ? selectedStoryContext.test_coverage
      : null;

  const completedReport =
    activeRun?.state.type === "completed" ? activeRun.state.value.report : null;

  // Bind the merge bar and Approve & Merge strictly to passedBuild.run_id and
  // its verification-review owner verdict.
  const passedBuild = taking?.state === "passed" ? taking : null;
  const eligibleRun =
    passedBuild !== null
      ? verifications.find((r) => r.run_id === passedBuild.run_id) ?? null
      : null;
  const eligibleReview =
    passedBuild !== null ? reviewsByRunId.get(passedBuild.run_id) ?? null : null;
  const eligibleReviewLoading =
    passedBuild !== null && reviewLoadingRunIds.has(passedBuild.run_id);
  const eligibleReviewStale =
    passedBuild !== null && staleReviewRunIds.has(passedBuild.run_id);
  const eligibleReviewError =
    passedBuild !== null ? reviewErrorsByRunId.get(passedBuild.run_id) ?? null : null;
  const eligibleReport =
    eligibleReview?.state.type === "completed"
      ? eligibleReview.state.value.report
      : eligibleRun?.state.type === "completed"
      ? eligibleRun.state.value.report
      : null;
  const eligibleBinariesDir =
    eligibleReview?.candidate_binaries_dir ?? eligibleRun?.candidate_binaries_dir;
  const freshEligibleReview =
    approvalObservationCurrent &&
    !eligibleReviewLoading &&
    !eligibleReviewStale &&
    eligibleReviewError === null
      ? eligibleReview
      : null;
  const ownerApproval = freshEligibleReview?.review.approval ?? null;
  const recordedApproval =
    ownerApproval?.state === "recorded" &&
    passedBuild !== null &&
    ownerApproval.candidate_commit === passedBuild.candidate_commit
      ? ownerApproval
      : null;
  const latestCardRevision =
    card.proposed_revision?.request_revision ?? card.request_revision;

  const matchedFindings =
    started !== null ? findingsMatchStartedBuild(card.change_id, started, testFindings) : null;

  const showLiveTargetSection =
    (liveTarget !== null && liveTarget.live_target.state !== "none") ||
    (architecture !== null && architecture.agent_policies.length > 0);

  const activeStarted =
    started !== null && taking?.state !== "dropped" ? started : null;
  const droppedTaking = taking?.state === "dropped" ? taking : null;

  const progressRun =
    passedBuild !== null
      ? eligibleRun
      : activeStarted !== null
      ? verifications.find((r) => isRunForActiveBuild(r, activeStarted)) ?? null
      : null;
  const progressCompletedReport =
    progressRun?.state.type === "completed" ? progressRun.state.value.report : null;
  const progressScenariosById = new Map(
    (progressCompletedReport?.scenarios ?? []).map((s) => [s.id, s])
  );

  const journeyCount = (card.stories ?? []).reduce(
    (sum, story) => sum + story.flows.length,
    0
  );
  const answeredCount = Object.values(card.answers ?? {}).filter(
    (val) => val.trim() !== ""
  ).length;

  const milestoneWorkspaceDone = activeStarted !== null;
  const milestoneTestsDone =
    activeStarted !== null &&
    (activeStarted.test_writer.tests.state === "accepted" ||
      activeStarted.test_writer.tests.state === "not_used");
  const milestoneImplDone =
    activeStarted !== null &&
    (taking?.state === "passed" ||
      taking?.state === "merged" ||
      activeStarted.builder.last_check_passed === true);
  const milestoneVerifyDone =
    activeStarted !== null &&
    (taking?.state === "passed" || taking?.state === "merged");
  const completedMilestones =
    Number(milestoneWorkspaceDone) +
    Number(milestoneTestsDone) +
    Number(milestoneImplDone) +
    Number(milestoneVerifyDone);

  let buildSummaryStatus = "0 of 4 steps complete · Ready to start build";
  if (taking?.state === "merged") {
    buildSummaryStatus = `Merged${
      targetBranch !== undefined ? " into " + targetBranch : ""
    } · All 4 build steps complete`;
  } else if (taking?.state === "passed") {
    buildSummaryStatus = `All 4 build checks passed · Ready to merge${
      targetBranch !== undefined ? " into " + targetBranch : ""
    }`;
  } else if (droppedTaking !== null) {
    buildSummaryStatus = changeBuild?.drafted_before_drop
      ? "Build stopped · Refresh the plan with the Architect before starting a new build"
      : "Build stopped · Ready to start a fresh build";
  } else if (activeStarted !== null) {
    const remainingParts: string[] = [];
    if (!milestoneTestsDone) {
      remainingParts.push(
        activeStarted.test_writer.tests.state === "needs_changes"
          ? "fix test findings"
          : "acceptance tests"
      );
    }
    if (!milestoneImplDone) {
      remainingParts.push(
        activeStarted.builder.last_check_passed === false
          ? "fix unit checks"
          : "implementation & unit checks"
      );
    }
    if (!milestoneVerifyDone) {
      remainingParts.push(
        progressRun?.state.type === "running"
          ? "running end-to-end verification"
          : "end-to-end verification"
      );
    }
    buildSummaryStatus =
      remainingParts.length > 0
        ? `${completedMilestones} of 4 steps complete · Remaining: ${remainingParts.join(", ")}`
        : `${completedMilestones} of 4 steps complete`;
  } else if (changeBuild?.drafted_before_drop) {
    buildSummaryStatus =
      "0 of 4 steps complete · Refresh the plan with the Architect to start";
  } else if (queueEntry !== undefined) {
    buildSummaryStatus = changeList?.build_paused
      ? `0 of 4 steps complete · Paused at #${queueIdx + 1} in Up next`
      : `0 of 4 steps complete · Queued at #${queueIdx + 1} in Up next`;
  }

  const latestWorkerExcerpt = (role: "builder" | "test_writer"): string | null => {
    const msgs = teamConversation?.messages ?? [];
    for (let idx = msgs.length - 1; idx >= 0; idx--) {
      const msg = msgs[idx];
      if (!isUserVisibleTeamMessage(msg) || msg.sender_role !== role) {
        continue;
      }
      const formatted = formatStudioMessageText(
        msg,
        teamSnapshot,
        teamConversation,
        changeList?.changes ?? []
      )
        .replace(/[`*_>#]+/g, "")
        .replace(/\s+/g, " ")
        .trim();
      if (formatted === "") {
        continue;
      }
      return formatted.length <= 92 ? formatted : formatted.slice(0, 91).trimEnd() + "…";
    }
    return null;
  };

  const describeLiveWorkerActivity = (
    role: StudioRole,
  ): { text: string; attention: boolean } | null => {
    const state = rolesByKey.get(role);
    if (state === undefined) {
      return null;
    }
    if (state.state === "needs_you") {
      return { text: describeRoleAttention(state.attention), attention: true };
    }
    if (state.state === "working" && state.activity !== undefined && state.activity !== "") {
      return { text: state.activity, attention: false };
    }
    return null;
  };

  const testerLive = describeLiveWorkerActivity("test_writer");
  const builderLive = describeLiveWorkerActivity("builder");
  const testerLatestNote = latestWorkerExcerpt("test_writer");
  const builderLatestNote = latestWorkerExcerpt("builder");
  const scenariosById = new Map(
    (completedReport?.scenarios ?? []).map((s) => [s.id, s])
  );

  return (
    <section
      id="highbay-results-merge-section"
      className="highbay-results-section"
      aria-labelledby="highbay-progress-heading"
    >
      <div className="highbay-section-header">
        <div className="highbay-field-row">
          <h3 id="highbay-progress-heading" className="highbay-section-heading" tabIndex={-1}>
            Build progress
          </h3>
          {taking?.state === "merged" ? (
            <Badge variant="success">
              Merged{targetBranch !== undefined ? " into " + targetBranch : ""}
            </Badge>
          ) : taking?.state === "passed" ? (
            <Badge variant="success">Ready to merge</Badge>
          ) : taking?.state === "building" ? (
            <Badge variant="accent">Building</Badge>
          ) : droppedTaking !== null ? (
            <Badge variant="outline">Stopped</Badge>
          ) : queueIdx >= 0 ? (
            <Badge variant="outline">Up next #{queueIdx + 1}</Badge>
          ) : null}
        </div>

        <div className="highbay-toolbar-actions">
          {onOpenPlanTab !== undefined ? (
            <Button
              id="highbay-view-architecture"
              variant="ghost"
              disabled={disabled}
              onClick={() => onOpenPlanTab(true)}
            >
              Diagram
            </Button>
          ) : null}
          <Button
            id="highbay-revise-confirmed-plan"
            variant="ghost"
            disabled={disabled}
            onClick={() =>
              onQuoteToArchitect("", {
                type: "refine_change",
                value: {
                  change_id: card.change_id,
                  request_revision: latestCardRevision,
                },
              })
            }
          >
            Revise plan…
          </Button>
          {started !== null &&
          (taking?.state === "building" ||
            taking?.state === "passed" ||
            taking?.state === "merged") ? (
            <Button
              id="highbay-rebuild-change"
              variant="ghost"
              disabled={disabled || rebuildBusy || dropBusy}
              onClick={() =>
                setConfirmRebuildTarget({
                  changeId: card.change_id,
                  startedAt: started.started_at,
                  requestRevision: card.request_revision,
                  takingState: taking.state,
                })
              }
            >
              Restart build…
            </Button>
          ) : null}
          {started !== null &&
          (taking?.state === "building" || taking?.state === "passed") ? (
            <Button
              id="highbay-change-drop-build"
              variant="ghost"
              disabled={disabled || dropBusy}
              onClick={() =>
                setConfirmDropTarget({
                  changeId: card.change_id,
                  startedAt: started.started_at,
                })
              }
            >
              Stop build…
            </Button>
          ) : null}
        </div>
      </div>

      {buildError !== null ? (
        <Alert id="highbay-build-error" variant="destructive" role="alert">
          <div className="highbay-banner-row">
            <span>{buildError}</span>
            {onDismissBuildError !== undefined ? (
              <Button
                id="highbay-dismiss-build-error"
                variant="secondary"
                disabled={disabled}
                onClick={onDismissBuildError}
              >
                Dismiss
              </Button>
            ) : (
              <Button
                id="highbay-build-refresh"
                variant="secondary"
                disabled={disabled}
                onClick={onRefreshBuild}
              >
                Retry
              </Button>
            )}
          </div>
        </Alert>
      ) : null}

      {/* Milestone Track & Remaining Work Overview */}
      <div id="highbay-build-overview-card" className="highbay-build-overview-card">
        <div className="highbay-build-progress-header">
          <p
            id="highbay-build-summary-status"
            className="highbay-build-summary-status"
            role="status"
            aria-live="polite"
          >
            <strong>{buildSummaryStatus}</strong>
          </p>
          <span className="highbay-muted highbay-build-plan-glance">
            {journeyCount > 0
              ? `${journeyCount} ${journeyCount === 1 ? "journey" : "journeys"} · `
              : ""}
            {card.examples.length} {card.examples.length === 1 ? "example" : "examples"}
            {answeredCount > 0
              ? ` · ${answeredCount} ${answeredCount === 1 ? "decision" : "decisions"}`
              : ""}
          </span>
        </div>

        <progress
          id="highbay-build-progress-bar"
          className="highbay-build-progress"
          max={4}
          value={completedMilestones}
          aria-labelledby="highbay-build-summary-status"
        />

        <ol id="highbay-build-milestones" className="highbay-milestone-list" role="list">
          <li
            className="highbay-milestone-step"
            data-state={
              milestoneWorkspaceDone
                ? "done"
                : queueEntry !== undefined
                ? "active"
                : "pending"
            }
          >
            <span className="highbay-milestone-indicator" aria-hidden="true">
              {milestoneWorkspaceDone ? "✓" : "1"}
            </span>
            <div className="highbay-milestone-copy">
              <strong>Workspace</strong>
              <span className="highbay-muted">
                {milestoneWorkspaceDone
                  ? "Branches ready"
                  : droppedTaking !== null
                  ? "Stopped"
                  : queueEntry !== undefined
                  ? `Queued #${queueIdx + 1}`
                  : "Waiting to start"}
              </span>
            </div>
          </li>

          <li
            className="highbay-milestone-step"
            data-state={
              milestoneTestsDone
                ? "done"
                : activeStarted !== null &&
                  (activeStarted.test_writer.tests.state === "needs_changes" ||
                    activeStarted.test_writer.tests.state === "could_not_run")
                ? "attention"
                : activeStarted !== null
                ? "active"
                : "pending"
            }
          >
            <span className="highbay-milestone-indicator" aria-hidden="true">
              {milestoneTestsDone ? "✓" : "2"}
            </span>
            <div className="highbay-milestone-copy">
              <strong>Acceptance tests</strong>
              <span className="highbay-muted">
                {activeStarted === null
                  ? journeyCount > 0
                    ? `${journeyCount} ${journeyCount === 1 ? "journey" : "journeys"} planned`
                    : "Evaluator suite"
                  : activeStarted.test_writer.tests.state === "not_used"
                  ? "Configured evaluator"
                  : activeStarted.test_writer.tests.state === "accepted"
                  ? `${
                      activeStarted.required_tests.length > 0
                        ? activeStarted.required_tests.length + " Story tests"
                        : "Tests"
                    } ready`
                  : activeStarted.test_writer.tests.state === "needs_changes"
                  ? `${activeStarted.test_writer.tests.finding_count} findings`
                  : activeStarted.test_writer.tests.state === "could_not_run"
                  ? "Check blocked"
                  : activeStarted.test_writer.tests.state === "reported"
                  ? "Checking tests…"
                  : activeStarted.test_writer.read
                  ? "Writing tests…"
                  : "Starting…"}
              </span>
            </div>
          </li>

          <li
            className="highbay-milestone-step"
            data-state={
              milestoneImplDone
                ? "done"
                : activeStarted?.builder.last_check_passed === false
                ? "attention"
                : activeStarted !== null
                ? "active"
                : "pending"
            }
          >
            <span className="highbay-milestone-indicator" aria-hidden="true">
              {milestoneImplDone ? "✓" : "3"}
            </span>
            <div className="highbay-milestone-copy">
              <strong>Implementation</strong>
              <span className="highbay-muted">
                {activeStarted === null
                  ? `${card.examples.length} ${
                      card.examples.length === 1 ? "example" : "examples"
                    } agreed`
                  : taking?.state === "passed" || taking?.state === "merged"
                  ? "Verified"
                  : activeStarted.builder.last_check_passed === true
                  ? "Unit checks passed"
                  : activeStarted.builder.last_check_passed === false
                  ? "Fixing unit checks"
                  : activeStarted.builder.read
                  ? "Implementing…"
                  : "Starting…"}
              </span>
            </div>
          </li>

          <li
            className="highbay-milestone-step"
            data-state={
              milestoneVerifyDone
                ? "done"
                : progressCompletedReport !== null && !progressCompletedReport.passed
                ? "attention"
                : progressRun?.state.type === "running"
                ? "active"
                : "pending"
            }
          >
            <span className="highbay-milestone-indicator" aria-hidden="true">
              {milestoneVerifyDone ? "✓" : "4"}
            </span>
            <div className="highbay-milestone-copy">
              <strong>Verification</strong>
              <span className="highbay-muted">
                {taking?.state === "merged"
                  ? `Merged${targetBranch !== undefined ? " into " + targetBranch : ""}`
                  : taking?.state === "passed"
                  ? "Ready to merge"
                  : progressRun?.state.type === "running"
                  ? "Running checks…"
                  : progressCompletedReport !== null && !progressCompletedReport.passed
                  ? `${progressCompletedReport.counts.failed} failed`
                  : "Runs after checks"}
              </span>
            </div>
          </li>
        </ol>

        {activeStarted !== null && activeStarted.required_tests.length > 0 ? (
          <div className="highbay-required-scenarios-row">
            <span className="highbay-muted">Scenarios:</span>
            {activeStarted.required_tests.map((req) => {
              const outcome = progressScenariosById.get(req.scenario)?.outcome;
              return (
                <Badge
                  key={req.scenario}
                  variant={
                    outcome === "passed"
                      ? "success"
                      : outcome === "failed"
                      ? "destructive"
                      : outcome === "harness_error"
                      ? "warning"
                      : "outline"
                  }
                >
                  {outcome === "passed"
                    ? `✓ ${req.scenario}`
                    : outcome === "failed"
                    ? `✕ ${req.scenario}`
                    : req.scenario}
                </Badge>
              );
            })}
          </div>
        ) : null}
      </div>

      {/* Case A: Not started yet or stopped (only when build state was validly read) */}
      {(started === null || droppedTaking !== null) && changeBuild !== null ? (
        <div className="highbay-queue-status-card" id="highbay-queue-status-card">
          {changeBuild?.drafted_before_drop ? (
            <Alert variant="warning">
              <p>
                <strong>Plan needs a quick refresh before building: </strong>
                {droppedTaking !== null
                  ? "This build was stopped. Ask the Architect to refresh the plan against your current project folder before starting a new build."
                  : "An earlier build was stopped after this plan was drafted. Ask the Architect to refresh the plan against your current project folder."}
              </p>
              {droppedTaking !== null && droppedTaking.kept_branches.length > 0 ? (
                <p className="highbay-muted">
                  Preserved branches: <code>{droppedTaking.kept_branches.join(", ")}</code>
                </p>
              ) : null}
              <div className="highbay-toolbar-actions">
                <Button
                  id="highbay-ask-refresh-after-drop"
                  variant={primaryAction === "ask_refresh_drop" ? "primary" : "secondary"}
                  disabled={disabled}
                  onClick={() =>
                    onQuoteToArchitect(
                      "Please refresh the Story and revise this change so it can build after the stopped build.",
                      {
                        type: "refine_change",
                        value: {
                          change_id: card.change_id,
                          request_revision: latestCardRevision,
                        },
                      }
                    )
                  }
                >
                  Ask Architect to refresh plan
                </Button>
              </div>
            </Alert>
          ) : queueEntry !== undefined ? (
            <>
              {queueEntry.last_error !== undefined ? (
                <Alert variant="warning">
                  <strong>Can&apos;t start: </strong>
                  {queueEntry.last_error}
                </Alert>
              ) : (
                <p>
                  {changeList?.build_paused ? (
                    <>
                      Waiting at <strong>#{queueIdx + 1} in Up next</strong> while builds are paused.
                    </>
                  ) : changeList?.open_build !== undefined ? (
                    <>
                      Queued at <strong>#{queueIdx + 1} in Up next</strong>. Starts automatically as
                      soon as the active build merges or stops.
                    </>
                  ) : (
                    <>
                      Queued at <strong>#{queueIdx + 1} in Up next</strong>. Starting build…
                    </>
                  )}
                </p>
              )}
              <div className="highbay-toolbar-actions">
                {changeList?.build_paused ? (
                  <Button
                    id="highbay-change-resume-builds"
                    variant={primaryAction === "resume_builds" ? "primary" : "secondary"}
                    disabled={disabled || pauseBusy}
                    onClick={onToggleBuildPaused}
                  >
                    {pauseBusy ? "Resuming…" : "Resume builds"}
                  </Button>
                ) : queueEntry.last_error !== undefined ? (
                  <>
                    <Button
                      variant="secondary"
                      disabled={disabled || queueBusy}
                      onClick={onStartBuildNow}
                    >
                      Retry build now
                    </Button>
                    <Button
                      variant="ghost"
                      disabled={disabled}
                      onClick={() =>
                        onQuoteToArchitect(
                          `Build could not start for “${changeShortTitle(
                            card.summary,
                            card.change_id
                          )}”: ${queueEntry.last_error}. Please help resolve this.`,
                          {
                            type: "refine_change",
                            value: {
                              change_id: card.change_id,
                              request_revision: latestCardRevision,
                            },
                          }
                        )
                      }
                    >
                      Ask Architect
                    </Button>
                  </>
                ) : null}
                {queueIdx > 0 ? (
                  <Button
                    variant="ghost"
                    disabled={disabled || queueBusy}
                    onClick={() =>
                      onSetBuildQueue([
                        card.change_id,
                        ...queueIds.filter((id) => id !== card.change_id),
                      ])
                    }
                  >
                    Move to #1
                  </Button>
                ) : null}
                <Button
                  variant="ghost"
                  disabled={disabled || queueBusy}
                  onClick={() =>
                    onSetBuildQueue(queueIds.filter((id) => id !== card.change_id))
                  }
                >
                  Hold in Planning
                </Button>
              </div>
            </>
          ) : (
            <div className="highbay-banner-row">
              <p>
                {card.approval !== undefined
                  ? "An earlier run of this change was approved, and no build is currently open. Queue or start a build when you want to verify and merge."
                  : droppedTaking !== null
                  ? "This stopped build has a refreshed plan and is ready to build again."
                  : "This agreed change is ready to build."}
              </p>
              <div className="highbay-toolbar-actions">
                <Button
                  id="highbay-queue-this-change"
                  variant={primaryAction === "queue_build" ? "primary" : "secondary"}
                  disabled={disabled || queueBusy}
                  onClick={() => onSetBuildQueue([...queueIds, card.change_id])}
                >
                  Queue in Up next
                </Button>
                {changeList?.open_build === undefined ? (
                  <Button
                    id="highbay-start-build-now"
                    variant="secondary"
                    disabled={disabled || queueBusy}
                    onClick={onStartBuildNow}
                  >
                    Build now
                  </Button>
                ) : null}
              </div>
            </div>
          )}
        </div>
      ) : null}

      {/* Case B: Active / Passed / Merged Build Progress */}
      {activeStarted !== null &&
      taking?.state === "building" &&
      teamSnapshot !== null &&
      (builderRole === undefined ||
        (activeStarted.test_writer.tests.state !== "not_used" && testerRole === undefined)) ? (
        <Alert id="highbay-build-setup-incomplete" variant="warning" role="status">
          <div className="highbay-banner-row">
            <span>
              <strong>Build setup needs a retry: </strong>
              Highbay saved this build before finishing its working copies or role registration.
            </span>
            <Button
              id="highbay-retry-build-setup"
              variant="secondary"
              disabled={disabled || queueBusy}
              onClick={() => onRetryBuildSetup(activeStarted.started_at)}
            >
              Retry build setup
            </Button>
          </div>
        </Alert>
      ) : activeStarted !== null &&
        taking?.state === "building" &&
        teamSnapshot !== null &&
        ((builderRole !== undefined &&
          (builderRole.state === "not_started" ||
            builderRole.state === "ended" ||
            builderRole.state === "error")) ||
          (activeStarted.test_writer.tests.state !== "not_used" &&
            activeStarted.test_writer.tests.state !== "accepted" &&
            testerRole !== undefined &&
            (testerRole.state === "not_started" ||
              testerRole.state === "ended" ||
              testerRole.state === "error"))) ? (
        <Alert id="highbay-workers-stopped-banner" variant="warning" role="status">
          <div className="highbay-banner-row">
            <span>
              <strong>Build agents are stopped: </strong>
              Start your Builder and Tester to continue this build, or choose another installed
              coding agent.
            </span>
            <div className="highbay-toolbar-actions">
              <Button
                id="highbay-start-stopped-workers"
                variant="secondary"
                disabled={disabled || queueBusy}
                onClick={onStartIdleWorkers}
              >
                Start workers
              </Button>
              <Button
                id="highbay-retry-build-setup"
                variant="ghost"
                disabled={disabled || queueBusy}
                onClick={() => onRetryBuildSetup(activeStarted.started_at)}
              >
                Retry build setup
              </Button>
              <Button variant="ghost" disabled={disabled} onClick={onOpenAgentSettings}>
                Choose agent / model…
              </Button>
            </div>
          </div>
        </Alert>
      ) : null}

      {activeStarted !== null ? (
        <div className="highbay-worker-cards" id="highbay-worker-cards">
          <div className="highbay-worker-card">
            <div className="highbay-worker-card-header">
              <div className="highbay-field-row">
                <strong>Tester</strong>
                <Badge
                  variant={
                    activeStarted.test_writer.tests.state === "accepted" ||
                    activeStarted.test_writer.tests.state === "not_used"
                      ? "success"
                      : activeStarted.test_writer.tests.state === "needs_changes" ||
                        activeStarted.test_writer.tests.state === "could_not_run"
                      ? "warning"
                      : "default"
                  }
                >
                  {activeStarted.test_writer.tests.state === "not_used"
                    ? "Stored evaluator"
                    : activeStarted.test_writer.tests.state === "assigned"
                    ? activeStarted.test_writer.read
                      ? "Writing tests"
                      : "Starting"
                    : activeStarted.test_writer.tests.state === "reported"
                    ? "Checking tests"
                    : activeStarted.test_writer.tests.state === "needs_changes"
                    ? `${activeStarted.test_writer.tests.finding_count} findings to fix`
                    : activeStarted.test_writer.tests.state === "accepted"
                    ? "Tests accepted"
                    : "Check blocked"}
                </Badge>
              </div>

              <div className="highbay-toolbar-actions">
                {testerRole !== undefined &&
                (taking?.state === "building" || taking?.state === "passed") ? (
                  <Button
                    id="highbay-message-tester"
                    variant="ghost"
                    disabled={disabled}
                    onClick={() => onMessageRole("test_writer")}
                  >
                    Message
                  </Button>
                ) : null}
                {testerRole?.has_terminal ? (
                  <Button
                    variant={testerRole.state === "needs_you" ? "secondary" : "ghost"}
                    onClick={(event) => onOpenRoleTerminal("test_writer", event.currentTarget)}
                  >
                    {testerRole.state === "needs_you" ? "Open terminal" : "Terminal"}
                  </Button>
                ) : null}
              </div>
            </div>

            {testerLive !== null ? (
              <p
                className={
                  "highbay-worker-live-step" +
                  (testerLive.attention ? " highbay-worker-live-attention" : "")
                }
              >
                <span
                  className={
                    "highbay-role-dot " +
                    (testerLive.attention
                      ? "highbay-role-dot-attention"
                      : "highbay-role-dot-working")
                  }
                  aria-hidden="true"
                />
                <span>{testerLive.text}</span>
              </p>
            ) : null}

            {testerLatestNote !== null ? (
              <p className="highbay-worker-latest-note highbay-muted">
                “{testerLatestNote}”
              </p>
            ) : null}

            {activeStarted.test_writer.tests.state === "could_not_run" ? (
              <p className="highbay-muted">
                {activeStarted.test_writer.tests.reason} — {activeStarted.test_writer.tests.step}
              </p>
            ) : null}
            {activeStarted.test_writer.tests.state === "accepted" ? (
              <p className="highbay-muted">{activeStarted.test_writer.tests.not_judged}</p>
            ) : null}
            {activeStarted.test_writer.tests.state === "needs_changes" ? (
              <details
                id="highbay-build-findings"
                className="highbay-disclosure"
                open={true}
                onToggle={(event) => {
                  if (event.currentTarget.open && matchedFindings === null) {
                    onLoadTestFindings();
                  }
                }}
              >
                <summary>
                  View test findings ({activeStarted.test_writer.tests.finding_count})
                </summary>
                {findingsLoading || matchedFindings === null ? (
                  <p className="highbay-muted">Loading findings…</p>
                ) : (
                  <ul className="highbay-compact-list">
                    {matchedFindings.findings.map((f, idx) => (
                      <li key={String(idx)}>{f}</li>
                    ))}
                  </ul>
                )}
              </details>
            ) : null}
          </div>

          <div className="highbay-worker-card">
            <div className="highbay-worker-card-header">
              <div className="highbay-field-row">
                <strong>Builder</strong>
                <Badge
                  variant={
                    taking?.state === "passed" || taking?.state === "merged"
                      ? "success"
                      : activeStarted.builder.last_check_passed === false
                      ? "warning"
                      : "default"
                  }
                >
                  {taking?.state === "merged"
                    ? "Merged"
                    : taking?.state === "passed"
                    ? "Verified"
                    : activeStarted.builder.last_check_passed === true
                    ? "Unit tests passed"
                    : activeStarted.builder.last_check_passed === false
                    ? "Fixing unit tests"
                    : activeStarted.builder.read
                    ? "Implementing"
                    : "Starting"}
                </Badge>
                {activeStarted.builder.head_commit !== undefined ? (
                  <code className="highbay-commit-pill">
                    {activeStarted.builder.head_commit.slice(0, 7)}
                  </code>
                ) : null}
              </div>

              <div className="highbay-toolbar-actions">
                {builderRole !== undefined &&
                (taking?.state === "building" || taking?.state === "passed") ? (
                  <Button
                    id="highbay-message-builder"
                    variant="ghost"
                    disabled={disabled}
                    onClick={() => onMessageRole("builder")}
                  >
                    Message
                  </Button>
                ) : null}
                {builderRole?.has_terminal ? (
                  <Button
                    variant={builderRole.state === "needs_you" ? "secondary" : "ghost"}
                    onClick={(event) => onOpenRoleTerminal("builder", event.currentTarget)}
                  >
                    {builderRole.state === "needs_you" ? "Open terminal" : "Terminal"}
                  </Button>
                ) : null}
              </div>
            </div>

            {builderLive !== null ? (
              <p
                className={
                  "highbay-worker-live-step" +
                  (builderLive.attention ? " highbay-worker-live-attention" : "")
                }
              >
                <span
                  className={
                    "highbay-role-dot " +
                    (builderLive.attention
                      ? "highbay-role-dot-attention"
                      : "highbay-role-dot-working")
                  }
                  aria-hidden="true"
                />
                <span>{builderLive.text}</span>
              </p>
            ) : null}

            {builderLatestNote !== null ? (
              <p className="highbay-worker-latest-note highbay-muted">
                “{builderLatestNote}”
              </p>
            ) : null}
          </div>
        </div>
      ) : null}

      {/* Verification Results */}
      {verifications.length > 0 ? (
        <div id="highbay-verification-card" className="highbay-verification-card">
          <div className="highbay-section-header">
            <div className="highbay-field-row">
              <strong>Verification results</strong>
              {activeRun?.state.type === "running" ? (
                <Badge variant="accent">Running checks…</Badge>
              ) : completedReport !== null ? (
                <Badge variant={completedReport.passed ? "success" : "destructive"}>
                  {completedReport.counts.passed} passed · {completedReport.counts.failed} failed
                  {completedReport.counts.harness_error > 0
                    ? ` · ${completedReport.counts.harness_error} couldn't run`
                    : ""}
                </Badge>
              ) : activeRun?.state.type === "not_completed" ? (
                <Badge variant="warning">Stopped in {activeRun.state.value.stage}</Badge>
              ) : null}
            </div>
            <div className="highbay-toolbar-actions">
              {completedReport !== null && completedReport.counts.failed > 0 ? (
                <Button
                  variant="ghost"
                  aria-pressed={showFailingOnly}
                  onClick={() => setShowFailingOnly((prev) => !prev)}
                >
                  {showFailingOnly ? "Show all checks" : "Show failing only"}
                </Button>
              ) : null}
              {verifications.length > 1 ? (
                <select
                  aria-label="Verification run"
                  className="highbay-input highbay-select-compact"
                  value={activeRun?.run_id ?? ""}
                  onChange={(event) => onSelectRunId(event.currentTarget.value)}
                >
                  {verifications.map((run, idx) => (
                    <option key={run.run_id} value={run.run_id}>
                      {idx === 0 ? "Latest run" : `Earlier run #${verifications.length - idx}`} (
                      {run.state.type === "completed"
                        ? run.state.value.report.passed
                          ? "Passed"
                          : "Failed"
                        : run.state.type === "running"
                        ? "Running"
                        : "Stopped"}
                      )
                    </option>
                  ))}
                </select>
              ) : null}
            </div>
          </div>

          {selectedBinariesDir !== undefined ? (
            <p id="highbay-run-binaries-dir" className="highbay-muted">
              <strong>Binaries built by this run: </strong>
              <code>{selectedBinariesDir}</code>
            </p>
          ) : null}

          {selectedTestSource?.source === "written_tests" ? (
            <p id="highbay-run-written-tests-notice" className="highbay-muted">
              {selectedTestSource.notice}
            </p>
          ) : null}

          {activeRun !== null ? (
            <details
              id="highbay-run-details"
              className="highbay-disclosure"
              open={selectedTestSource?.source === "written_tests"}
            >
              <summary>
                <strong>Candidate and run details</strong>
                <span className="highbay-muted">
                  {selectedTestSource?.source === "written_tests"
                    ? "Tester-written tests"
                    : "Configured evaluator"}
                </span>
              </summary>
              <div className="highbay-stack">
                <p className="highbay-muted">
                  <strong>Candidate commit: </strong>
                  <code>{activeRun.candidate_commit}</code>
                  {" · "}
                  <strong>
                    {selectedTestSource?.source === "written_tests"
                      ? "Accepted tests commit: "
                      : "Evaluator commit: "}
                  </strong>
                  <code>
                    {selectedTestSource?.source === "written_tests"
                      ? selectedTestSource.commit
                      : activeRun.suite_commit}
                  </code>
                </p>
                {recordedRunCoverage !== null ? (
                  <div>
                    <strong>Tester&apos;s stated coverage</strong>
                    {recordedRunCoverage.answers.length === 0 &&
                    recordedRunCoverage.examples.length === 0 ? (
                      <p className="highbay-muted">Not stated</p>
                    ) : (
                      <ul className="highbay-compact-list">
                        {recordedRunCoverage.answers.map((ans) => {
                          const stmts = recordedRunCoverage.coverage_statements.filter((s) =>
                            s.question_ids.includes(ans.id)
                          );
                          return (
                            <li key={"ans-" + ans.id}>
                              <strong>{ans.question}: </strong>
                              <span>{ans.answer}</span>
                              {" — "}
                              {stmts.length > 0
                                ? stmts.map((s) => `${s.scenario} (${s.explanation})`).join("; ")
                                : "Not stated"}
                            </li>
                          );
                        })}
                        {recordedRunCoverage.examples.map((ex) => {
                          const stmts = recordedRunCoverage.coverage_statements.filter((s) =>
                            s.example_ids.includes(ex.id)
                          );
                          return (
                            <li key={"ex-" + ex.id}>
                              <strong>{ex.scenario}</strong> ({ex.input_summary} &rarr;{" "}
                              {ex.expected_outcome})
                              {" — "}
                              {stmts.length > 0
                                ? stmts.map((s) => `${s.scenario} (${s.explanation})`).join("; ")
                                : "Not stated"}
                            </li>
                          );
                        })}
                      </ul>
                    )}
                  </div>
                ) : selectedStoryContext !== null ? (
                  <p className="highbay-muted">
                    <strong>Tester&apos;s stated coverage: </strong>
                    Not stated
                  </p>
                ) : null}
              </div>
            </details>
          ) : null}

          {selectedReview?.review.approval.state === "blocked" &&
          passedBuild?.run_id !== activeRun?.run_id ? (
            <Alert variant="warning" role="status">
              <strong>Approval is unavailable for this result. </strong>
              {selectedReview.review.approval.reason}
            </Alert>
          ) : null}

          {activeRun?.state.type === "not_completed" ? (
            <Alert variant="warning">
              <strong>Verification stopped during {activeRun.state.value.stage}: </strong>
              {activeRun.state.value.summary}
            </Alert>
          ) : null}

          {completedReport !== null ? (
            <ol className="highbay-scenario-list" role="list">
              {completedReport.scenarios
                .filter((s) => !showFailingOnly || s.outcome !== "passed")
                .map((scenario) => (
                  <li key={scenario.id} className="highbay-scenario-row">
                    <div className="highbay-scenario-top">
                      <div className="highbay-field-row">
                        <Badge
                          variant={
                            scenario.outcome === "passed"
                              ? "success"
                              : scenario.outcome === "failed"
                              ? "destructive"
                              : "warning"
                          }
                        >
                          {scenario.outcome === "passed"
                            ? "✓ Passed"
                            : scenario.outcome === "failed"
                            ? "✕ Failed"
                            : scenario.outcome === "harness_error"
                            ? "⊘ Couldn't run"
                            : "– Not run"}
                        </Badge>
                        <strong>{scenario.id}</strong>
                      </div>
                      {scenario.outcome !== "passed" ? (
                        <div className="highbay-toolbar-actions">
                          <Button
                            variant="ghost"
                            disabled={disabled}
                            onClick={() =>
                              onQuoteToArchitect(
                                `Scenario “${scenario.id}” failed verification${
                                  scenario.error ? " (" + scenario.error + ")" : ""
                                }. Please help resolve this.`,
                                {
                                  type: "refine_change",
                                  value: {
                                    change_id: card.change_id,
                                    request_revision: latestCardRevision,
                                  },
                                }
                              )
                            }
                          >
                            Ask Architect to fix
                          </Button>
                          <Button
                            variant="ghost"
                            disabled={disabled}
                            onClick={() =>
                              onQuoteToArchitect(
                                `The expected behavior in scenario “${scenario.id}” should be updated to: `,
                                {
                                  type: "refine_change",
                                  value: {
                                    change_id: card.change_id,
                                    request_revision: latestCardRevision,
                                  },
                                }
                              )
                            }
                          >
                            Update expectation…
                          </Button>
                        </div>
                      ) : null}
                    </div>
                    {scenario.error !== undefined ? (
                      <p className="highbay-scenario-error">{scenario.error}</p>
                    ) : null}
                    {scenario.checks && scenario.checks.some((c) => !c.passed && c.diagnostic) ? (
                      <ul className="highbay-compact-list">
                        {scenario.checks
                          .filter((c) => !c.passed)
                          .map((c, idx) => (
                            <li key={String(idx)}>
                              <strong>{c.name}: </strong>
                              {c.diagnostic ?? "Failed"}
                            </li>
                          ))}
                      </ul>
                    ) : null}
                  </li>
                ))}
            </ol>
          ) : null}
        </div>
      ) : null}

      {/* Contextual Live Target & Model Settings (only for AI services or active live target) */}
      {showLiveTargetSection ? (
        <details id="highbay-live-target-disclosure" className="highbay-disclosure">
          <summary>
            <strong>Live preview &amp; AI model</strong>
            <span className="highbay-muted">
              {liveTarget?.live_target.state === "running"
                ? "Running at " + liveTarget.live_target.url
                : modelConnection?.connection.kind === "direct"
                ? `${modelConnection.connection.provider} / ${modelConnection.connection.model_name}`
                : modelConnection?.connection.kind === "gateway"
                ? "Gateway " + modelConnection.connection.gateway_addr
                : "Configure live target model"}
            </span>
          </summary>
          <div className="highbay-stack">
            {liveTargetError !== null ? (
              <Alert variant="destructive" role="alert">
                {liveTargetError}
              </Alert>
            ) : null}
            {liveTarget?.live_target.state === "running" ? (
              <div className="highbay-banner-row">
                <span>
                  Running live preview at <code>{liveTarget.live_target.url}</code>
                </span>
                <Button
                  id="highbay-stop-live-target"
                  variant="ghost"
                  disabled={disabled || liveTargetBusy}
                  onClick={onStopLiveTarget}
                >
                  {liveTargetBusy ? "Stopping…" : "Stop live preview"}
                </Button>
              </div>
            ) : liveTarget?.live_target.state === "ended" ||
              liveTarget?.live_target.state === "not_confirmed_stopped" ? (
              <p className="highbay-muted">{liveTarget.live_target.message}</p>
            ) : null}

            <div className="highbay-field-row">
              <Button
                variant="pill"
                aria-pressed={modelMode === "direct"}
                onClick={() => setModelMode("direct")}
              >
                Direct provider
              </Button>
              <Button
                variant="pill"
                aria-pressed={modelMode === "gateway"}
                onClick={() => setModelMode("gateway")}
              >
                Model gateway
              </Button>
            </div>
            {modelMode === "direct" ? (
              <div className="highbay-field-row">
                <label className="highbay-field-label">
                  Provider
                  <select
                    className="highbay-input"
                    value={providerInput}
                    onChange={(e) =>
                      setProviderInput(
                        e.currentTarget.value === "openai" ? "openai" : "anthropic"
                      )
                    }
                  >
                    <option value="anthropic">Anthropic</option>
                    <option value="openai">OpenAI</option>
                  </select>
                </label>
                <label className="highbay-field-label">
                  Model name
                  <input
                    type="text"
                    className="highbay-input"
                    placeholder="claude-sonnet-4-6"
                    value={modelInput}
                    onChange={(e) => setModelInput(e.currentTarget.value)}
                  />
                </label>
                <Button
                  variant="secondary"
                  disabled={disabled || modelBusy || modelInput.trim() === ""}
                  onClick={() =>
                    onConfigureModel({
                      provider: providerInput,
                      model_name: modelInput.trim(),
                    })
                  }
                >
                  {modelBusy ? "Saving…" : "Apply model"}
                </Button>
              </div>
            ) : (
              <div className="highbay-field-row">
                <label className="highbay-field-label">
                  Gateway host:port
                  <input
                    type="text"
                    className="highbay-input"
                    placeholder="127.0.0.1:9090"
                    value={gatewayInput}
                    onChange={(e) => setGatewayInput(e.currentTarget.value)}
                  />
                </label>
                <Button
                  variant="secondary"
                  disabled={disabled || modelBusy || gatewayInput.trim() === ""}
                  onClick={() => onConfigureModel({ gateway_addr: gatewayInput.trim() })}
                >
                  {modelBusy ? "Saving…" : "Attach gateway"}
                </Button>
              </div>
            )}
          </div>
        </details>
      ) : null}

      {/* Combined Final Action: Approve & Merge into <target_branch> */}
      {passedBuild !== null &&
      ((eligibleReport !== null && eligibleReport.passed) ||
        eligibleReview !== null ||
        eligibleReviewLoading ||
        eligibleReviewError !== null) ? (
        <div id="highbay-merge-bar" className="highbay-sticky-bar highbay-merge-bar">
          {mergeError !== null ? (
            <Alert id="highbay-merge-error" variant="destructive" role="alert">
              <div>{mergeError}</div>
              {eligibleBinariesDir !== undefined ? (
                <p>
                  <strong>Binaries built by this run: </strong>
                  <code>{eligibleBinariesDir}</code>
                </p>
              ) : null}
            </Alert>
          ) : null}
          {eligibleReviewError !== null ? (
            <Alert id="highbay-review-read-error" variant="destructive" role="alert">
              <div className="highbay-banner-row">
                <span>
                  <strong>Could not verify current approval requirements: </strong>
                  {eligibleReviewError}
                </span>
                <Button
                  variant="secondary"
                  disabled={disabled || eligibleReviewLoading}
                  onClick={() => onRefreshRunReview(passedBuild.run_id)}
                >
                  Retry
                </Button>
              </div>
            </Alert>
          ) : null}
          {ownerApproval?.state === "blocked" ? (
            <Alert id="highbay-approve-blocked" variant="warning" role="status">
              <div className="highbay-banner-row">
                <div>
                  <strong>Approval is unavailable for this result. </strong>
                  {ownerApproval.reason}
                  {eligibleBinariesDir !== undefined ? (
                    <p>
                      <strong>Binaries built by this run: </strong>
                      <code>{eligibleBinariesDir}</code>
                    </p>
                  ) : null}
                </div>
                <Button
                  variant="secondary"
                  disabled={disabled || eligibleReviewLoading}
                  onClick={() => onRefreshRunReview(passedBuild.run_id)}
                >
                  Recheck approval
                </Button>
              </div>
            </Alert>
          ) : ownerApproval?.state === "unverified" ? (
            <Alert id="highbay-unverified-approval-reason" variant="warning" role="status">
              <div className="highbay-banner-row">
                <div>
                  <strong>Saved approval needs checking: </strong>
                  {ownerApproval.reason}
                  {eligibleBinariesDir !== undefined ? (
                    <p>
                      <strong>Binaries built by this run: </strong>
                      <code>{eligibleBinariesDir}</code>
                    </p>
                  ) : null}
                </div>
                <Button
                  variant="secondary"
                  disabled={disabled || eligibleReviewLoading}
                  onClick={() => onRefreshRunReview(passedBuild.run_id)}
                >
                  Recheck approval
                </Button>
              </div>
            </Alert>
          ) : null}
          {!passedBuild.base_in_branch ? (
            <Alert variant="warning">
              Your checked-out branch history changed after this build started. Merging brings the
              earlier history back, or you can stop this build and restart on the current branch.
            </Alert>
          ) : null}
          <div className="highbay-sticky-bar-row">
            <div className="highbay-sticky-bar-copy">
              {recordedApproval !== null ? (
                <>
                  <strong>Approved · Ready to merge</strong>
                  <span className="highbay-muted">
                    {" · "}
                    Approval is saved. Resolve any local Git issue above and merge into{" "}
                    <code>{targetBranch ?? "your branch"}</code>.
                  </span>
                </>
              ) : !approvalObservationCurrent ? (
                <strong>
                  {connectionOutage
                    ? "Reconnecting to Highbay server — approval pauses until this page is up to date."
                    : pendingApprovalRead
                    ? "Checking approval requirements…"
                    : "Use Retry on the error above before merging."}
                </strong>
              ) : eligibleReviewLoading ? (
                <strong>Checking approval requirements…</strong>
              ) : eligibleReviewError !== null ? (
                <strong>Use Retry on the error above before merging.</strong>
              ) : eligibleReviewStale ? (
                <strong>Checking approval requirements…</strong>
              ) : ownerApproval?.state === "blocked" ? (
                <strong>Resolve the approval requirement above before merging.</strong>
              ) : ownerApproval?.state === "unverified" ? (
                <strong>Saved approval cannot be verified right now.</strong>
              ) : targetBranch === undefined ? (
                <>
                  <strong>Check out a local Git branch to merge</strong>
                  <span className="highbay-muted">
                    {" · "}
                    Your project folder is currently on a detached HEAD.
                  </span>
                </>
              ) : (
                <>
                  <strong>
                    {eligibleReport !== null
                      ? `All ${eligibleReport.counts.passed} verification checks passed`
                      : "Verification passed"}
                  </strong>
                  <span className="highbay-muted">
                    {" · "}
                    Merges verified code and tests into <code>{targetBranch}</code>.
                  </span>
                </>
              )}
            </div>
            <div className="highbay-toolbar-actions">
              {recordedApproval !== null ? (
                <Button
                  id="highbay-merge-change"
                  variant={primaryAction === "retry_merge" ? "primary" : "secondary"}
                  disabled={
                    disabled || mergeBusy || targetBranch === undefined
                  }
                  onClick={() => {
                    if (targetBranch !== undefined) {
                      onRetryMerge(
                        recordedApproval.candidate_commit,
                        recordedApproval.report_digest,
                        targetBranch
                      );
                    }
                  }}
                >
                  {mergeBusy
                    ? "Merging…"
                    : targetBranch !== undefined
                    ? `Merge into ${targetBranch}`
                    : "Merge"}
                </Button>
              ) : (
                <Button
                  id="highbay-approve-and-merge"
                  variant={primaryAction === "approve_and_merge" ? "primary" : "secondary"}
                  disabled={
                    disabled ||
                    mergeBusy ||
                    targetBranch === undefined ||
                    changeList?.approval_available === false ||
                    ownerApproval?.state !== "available" ||
                    eligibleReport === null
                  }
                  onClick={() => {
                    if (targetBranch !== undefined && eligibleReport !== null) {
                      onApproveAndMerge(
                        passedBuild.candidate_commit,
                        eligibleReport.report_digest,
                        targetBranch
                      );
                    }
                  }}
                >
                  {mergeBusy
                    ? "Approving & merging…"
                    : targetBranch !== undefined
                    ? `Approve & Merge into ${targetBranch}`
                    : "Approve & Merge"}
                </Button>
              )}
            </div>
          </div>
        </div>
      ) : null}

      <ModalDialog
        id="highbay-change-drop-dialog"
        open={
          confirmDropTarget !== null &&
          started !== null &&
          confirmDropTarget.changeId === card.change_id &&
          confirmDropTarget.startedAt === started.started_at
        }
        title="Stop this build?"
        description={`Stops Builder and Tester on “${changeShortTitle(card.summary, card.change_id)}” and frees the build queue.`}
        onClose={() => setConfirmDropTarget(null)}
        footer={
          <div className="highbay-toolbar-actions">
            <Button variant="ghost" onClick={() => setConfirmDropTarget(null)}>
              Keep building
            </Button>
            {confirmDropTarget !== null &&
            started !== null &&
            confirmDropTarget.changeId === card.change_id &&
            confirmDropTarget.startedAt === started.started_at ? (
              <Button
                id="highbay-change-confirm-drop"
                variant="secondary"
                disabled={disabled || dropBusy}
                onClick={() => {
                  const target = confirmDropTarget;
                  setConfirmDropTarget(null);
                  onDropBuild(target.startedAt);
                }}
              >
                {dropBusy ? "Stopping…" : "Stop build"}
              </Button>
            ) : null}
          </div>
        }
      >
        <p>
          Your agreed Change Card stays saved, and any commits already made remain on this
          build&apos;s Git branches. Before building this or earlier-drafted plans again, the
          Architect refreshes the plan against your current project folder.
        </p>
      </ModalDialog>

      <ModalDialog
        id="highbay-rebuild-dialog"
        open={
          confirmRebuildTarget !== null &&
          started !== null &&
          confirmRebuildTarget.changeId === card.change_id &&
          confirmRebuildTarget.startedAt === started.started_at &&
          confirmRebuildTarget.requestRevision === card.request_revision &&
          (taking?.state === "building" ||
            taking?.state === "passed" ||
            taking?.state === "merged") &&
          confirmRebuildTarget.takingState === taking.state
        }
        title="Restart this build?"
        description={
          confirmRebuildTarget?.takingState === "merged"
            ? "Starts a new build from your checked-out branch as it is now, with fresh assignments for Builder and Tester."
            : "Resets Builder and Tester assignments on this build so tests and verification run again from scratch."
        }
        onClose={() => setConfirmRebuildTarget(null)}
        footer={
          <div className="highbay-toolbar-actions">
            <Button variant="ghost" onClick={() => setConfirmRebuildTarget(null)}>
              Cancel
            </Button>
            {confirmRebuildTarget !== null &&
            started !== null &&
            confirmRebuildTarget.changeId === card.change_id &&
            confirmRebuildTarget.startedAt === started.started_at &&
            confirmRebuildTarget.requestRevision === card.request_revision &&
            (taking?.state === "building" ||
              taking?.state === "passed" ||
              taking?.state === "merged") &&
            confirmRebuildTarget.takingState === taking.state ? (
              <Button
                id="highbay-confirm-rebuild"
                variant="secondary"
                disabled={disabled || rebuildBusy}
                onClick={() => {
                  const target = confirmRebuildTarget;
                  setConfirmRebuildTarget(null);
                  onRebuild(target.startedAt, target.takingState);
                }}
              >
                {rebuildBusy ? "Restarting…" : "Restart build"}
              </Button>
            ) : null}
          </div>
        }
      >
        <p>
          {confirmRebuildTarget?.takingState === "merged"
            ? "Commits already merged into your branch stay untouched. Earlier verification reports remain readable for history."
            : "The current Tester report and verdict are cleared, and tests must be checked and accepted again before verification."}
        </p>
      </ModalDialog>
    </section>
  );
}
