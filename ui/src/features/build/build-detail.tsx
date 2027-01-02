// BuildDetailPane renders the stable right-hand detail surface for the active
// List-Detail Build selection: setup preparation, service slices, acceptance
// tests, or verification attempts,
// persistent repair causes, and the in-place completion hero.
import React, { useId, useRef, useState } from "react";
import { agentActivityRestartLabel, agentReportHeading, agentReportHistoryLine } from "../../domain/activity";
import { displayFilePath } from "../../domain/file-paths";
import type { WorkspaceAddress } from "../../domain/journey";
import { unconfirmedLaunchMessage, type UnconfirmedAgentLaunch } from "../../domain/launch-choices";
import {
  formatRelativeTime, formatSenderName, humanizeSlug,
} from "../../domain/roles";
import { currentStartupFailure, type StartupChanges } from "../../domain/service-startup";
import { attemptMissingTestsOnly, missingTestsNoun } from "../../domain/verification";
import type {
  AutoVerifyFailure, BuilderSliceProgress, BuildTargetProgress, BuildVerificationProgress,
  BuildWorkerBlocker, TeamRoleState, VerificationAttempt, VerificationFailure,
  WorkspaceActivity, WorkspaceAgentActivity, WorkspaceServiceStartup,
} from "../../types";
import {
  describeWorkerBlocker, describeWorkersWaiting, describeWorkerWait, isStartableBlocker, serviceFilesSource, testerTakesMessage,
  workerWait,
  type BuildRowStatus, type BuildSetupStepRow, type BuildStageListItem, type BuildTesterStatus, type WorkerWait,
} from "./build-model";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import { BuildTestsDetail, type BuildPrepareTestsAction } from "./build-tests-detail";
import { IgnoredCollisionPaths } from "./ignored-collision-paths";
import { ServiceStartupReviewCard } from "./service-startup-review";
import { VerificationFailureReply, type VerificationReplyActions } from "./verification-failure-reply";
import {
  Alert, Badge, Button, CopyRecoveryDialog, FileReviewRows, Icon, LinkButton, ProgressChecklist, RoleAvatar,
  WorkspaceLink, WorkspaceWriteButton, canFocusCopyRecovery, useCheckSettling, useFocusOnRemoval, writeClipboardText,
} from "../../ui";

// BuildServiceDetailRow carries the data required to render one service slice detail pane.
export interface BuildServiceDetailRow {
  id: string;
  title: string;
  detail: string;
  checked: boolean;
  active?: boolean;
  rechecking?: boolean;
  attention?: boolean;
  conflicts: readonly string[];
  // A working or checked slice can have files to review.
  state: BuilderSliceProgress["state"];
  sliceCommit?: string;
  address?: WorkspaceAddress;
  // copyUpdate lets the owner inspect the matching service's held Builder copy.
  copyUpdate?: React.ReactNode;
  builder?: TeamRoleState;
  // activity is the Builder's live activity, for its actions in this row.
  activity?: WorkspaceAgentActivity;
  // report is that activity while it reports on this build, for its checklist.
  report?: WorkspaceAgentActivity;
  blocker?: BuildWorkerBlocker;
}

// BuildWorkerActions uses the selected row's agent for all three actions.
export interface BuildWorkerActions {
  visibleTerminal?: string;
  restarting: boolean;
  message: (role: TeamRoleState) => void;
  terminal: (role: TeamRoleState, trigger: HTMLButtonElement) => void;
  restart: (role: TeamRoleState) => void;
  unconfirmedLaunch?: (role: TeamRoleState["role"], serviceKey?: string) => UnconfirmedAgentLaunch | undefined;
}

// BuildFlowLabel keeps the authored title separate from the service or area
// that distinguishes flows with the same title.
export interface BuildFlowLabel {
  title: string;
  qualifier?: string;
}

export interface BuildDetailPaneProps {
  projectName?: string;
  selectedRow?: BuildStageListItem;
  targetID?: string;
  workerActions?: BuildWorkerActions;
  phase: BuildTargetProgress["phase"];
  paused: boolean;
  offline: boolean;
  busy: boolean;
  availability: WorkspaceActionAvailability;
  nowMs: number;
  allReady?: boolean;
  loadingSlices?: boolean;
  preparationSteps: readonly BuildSetupStepRow[];
  services: readonly BuildServiceDetailRow[];
  testerStatus?: BuildTesterStatus;
  prepareTests?: BuildPrepareTestsAction;
  testerRecovery?: React.ReactNode;
  testerRole?: TeamRoleState;
  // testerActivity is the Tester's activity while it owes work, for its actions.
  testerActivity?: WorkspaceAgentActivity;
  // testerReport is that activity while its report shows in Build.
  testerReport?: WorkspaceAgentActivity;
  testerBlocker?: BuildWorkerBlocker;
  verification?: BuildVerificationProgress;
  verificationReplies?: VerificationReplyActions;
  serviceStartup?: BuildTargetProgress["service_startup"];
  startupAction?: WorkspaceServiceStartup["action"];
  startupChanges?: StartupChanges;
  autoVerifyFailure?: AutoVerifyFailure;
  hasRecovery: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  flowLabels?: ReadonlyMap<string, BuildFlowLabel>;
  flowServices?: ReadonlyMap<string, ReadonlySet<string>>;
  singleServiceKey?: string;
  verdict?: WorkspaceAddress;
  testFeedback?: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
  onFocusAgent?: (role: TeamRoleState, opener: HTMLButtonElement) => void;
  // onReviewFiles opens the evidence available for a working or checked service.
  onReviewFiles?: (serviceKey: string) => void;
  onVerifyNow?: () => void;
  onApproveStartup?: (version: string) => void;
  onMessageTester?: () => void;
  // onOpenRow opens another Build row's detail, as selecting it in the list does.
  onOpenRow?: (key: string) => void;
}

// BuildStatusMark renders an accessible non-color-only status icon for each Build stage row.
export function BuildStatusMark({ status, animated, settle = false }: {
  status: BuildRowStatus;
  animated: boolean;
  settle?: boolean;
}) {
  const settling = useCheckSettling(status === "done", settle);
  const mark = status === "active" && !animated ? "pending" : status;
  return (
    <span className="build-status-mark" data-status={mark} data-check-settling={settling || undefined}
      data-animated={status === "active" && animated || undefined} aria-hidden="true">
      {status === "done" ? <Icon name="check" />
        : status === "failed" ? <Icon name="close" />
        : status === "attention" ? <Icon name="warn" />
        : null}
    </span>
  );
}

// formatFailureFlowLabel resolves a plain-English flow title from the agreed
// design snapshot so raw snake_case flow keys never leak into Build chrome.
function formatFailureFlowLabel(flowKey: string, flowLabels?: ReadonlyMap<string, BuildFlowLabel>): BuildFlowLabel {
  const resolved = flowLabels?.get(flowKey);
  if (resolved !== undefined && resolved.title !== "") return resolved;
  const words = flowKey.replace(/[_-]+/g, " ").trim();
  return { title: words === "" ? flowKey : words[0].toUpperCase() + words.slice(1) };
}

// failureTargetName keeps the service identity when titles collide and lets
// checks share matching display text while retaining each flow's qualifier.
function failureTargetName(
  failure: VerificationFailure,
  serviceTitles?: ReadonlyMap<string, string>,
  flowLabels?: ReadonlyMap<string, BuildFlowLabel>,
): { service?: string; flow?: string; qualifier?: string } {
  const flow = failure.flow_key === undefined ? undefined : formatFailureFlowLabel(failure.flow_key, flowLabels);
  const key = failure.service_key;
  if (key === undefined) return { flow: flow?.title, qualifier: flow?.qualifier };
  const title = serviceTitles?.get(key) ?? key;
  const sharedTitle = [...(serviceTitles ?? [])].some(([id, name]) => id !== key && name === title);
  const service = sharedTitle ? `${title} (${key})` : title;
  return { service, flow: flow?.title, qualifier: flow?.qualifier === title ? undefined : flow?.qualifier };
}

// VerificationAttemptSummary renders one verification attempt and its holdout-safe failure reasons.
function VerificationAttemptSummary({
  attempt, label, tone, nowMs, showAge = true, serviceTitles, flowLabels, verificationReplies, singleServiceKey,
}: {
  attempt: VerificationAttempt;
  label: string;
  tone: "failed" | "active" | "neutral";
  nowMs: number;
  showAge?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  flowLabels?: ReadonlyMap<string, BuildFlowLabel>;
  verificationReplies?: VerificationReplyActions;
  singleServiceKey?: string;
}) {
  const [openedReply, setOpenedReply] = useState<string>();
  const reasonPrefix = useId();
  const acceptedMs = Date.parse(attempt.accepted_at);
  const age = showAge && Number.isFinite(acceptedMs) ? formatRelativeTime(acceptedMs, nowMs) : "";
  // Adjacent attributed checks can share the complete diagnostic while each
  // row keeps the exact check that can receive a reply.
  const attributed = (failure: VerificationFailure) =>
    failure.check !== undefined || failure.service_key !== undefined || failure.flow_key !== undefined;
  const failures: [VerificationFailure, ...VerificationFailure[]][] = [];
  for (const failure of attempt.failure_reasons) {
    const group = failures.at(-1);
    const previous = group?.[0];
    if (group !== undefined && previous !== undefined &&
        (failure.check === undefined) === (previous.check === undefined) &&
        failure.reason === previous.reason && !failure.reason.endsWith("…") &&
        attributed(failure) && attributed(previous)) {
      group.push(failure);
    } else {
      failures.push([failure]);
    }
  }
  return (
    <section className="build-attempt-card" data-tone={tone}>
      <div className="build-attempt-head">
        <h3 className="build-attempt-title">
          <BuildStatusMark status={tone === "failed" ? "failed" : tone === "active" ? "active" : "done"} animated={tone === "active"} />
          <span role={tone === "failed" ? "alert" : undefined}>{label}</span>
        </h3>
        {age === "" ? null : <time className="build-attempt-age">{age}</time>}
      </div>
      {failures.length === 0 ? null : (
        <ul className="build-failure-list">
          {failures.map((group, index) => {
            const rows = group.map(failure => ({ failure, ...failureTargetName(failure, serviceTitles, flowLabels) }));
            const checks = rows.flatMap(({ failure, service, qualifier, flow }) => failure.check === undefined ? []
              : [{ check: failure.check, builder: failure.builder, service, qualifier, flow }]);
            const reason = group[0].reason;
            const first = checks[0];
            if (first === undefined) {
              return (
                <li key={`${index}-${reason}`}>
                  <span data-verification-reason>{reason}</span>
                  {rows.some(({ service, flow }) => service !== undefined || flow !== undefined) ? (
                    <span className="build-failure-meta">
                      {rows.map(({ service, qualifier, flow }, position) => service === undefined && flow === undefined ? null
                        : <Badge key={position} variant="outline">{[service, qualifier, flow].filter(Boolean).join(" · ")}</Badge>)}
                    </span>
                  ) : null}
                </li>
              );
            }
            const sharedTitle = checks.length > 1 && checks.every(({ flow }) => flow === first.flow) ? first.flow : undefined;
            const labels = checks.map(({ service, qualifier, flow }) => [service, qualifier, sharedTitle === undefined ? flow : undefined]
              .filter(Boolean).join(" · "));
            const scenarios = checks.map(({ check }) => humanizeSlug(check.scenario_id));
            const reasonID = `${reasonPrefix}-${index}`;
            return (
              <li key={JSON.stringify([attempt.run_id, first.check.scenario_id, first.check.check_index])} data-verification-summary>
                {sharedTitle === undefined ? null : <strong className="build-failure-flow">{sharedTitle}</strong>}
                <span id={reasonID} data-verification-reason>{reason}</span>
                <ul className="build-failed-checks">
                  {checks.map(({ check, builder }, position) => {
                    const rowKey = JSON.stringify([attempt.run_id, check.scenario_id, check.check_index]);
                    const label = labels[position];
                    const needsDetail = label === "" || labels.some((other, index) => index !== position && other === label);
                    const duplicateScenario = checks.some(({ check: other }, index) => index !== position &&
                      labels[index] === label && scenarios[index] === scenarios[position] && other.check_index === check.check_index);
                    const scenario = duplicateScenario ? check.scenario_id : scenarios[position];
                    const title = needsDetail
                      ? [label, `${scenario}, check ${check.check_index + 1}`].filter(Boolean).join(" · ")
                      : label;
                    let checkLine: HTMLLIElement | null = null;
                    return (
                      <li key={rowKey} className="build-failed-check"
                        data-verification-run={attempt.run_id}
                        data-verification-scenario={check.scenario_id}
                        data-verification-check={check.check_index}
                        aria-describedby={reasonID} ref={(line) => { checkLine = line; }} tabIndex={-1}>
                        <strong>{title}</strong>
                        {verificationReplies === undefined ? null : (
                          <VerificationFailureReply
                            key={verificationReplies.draftScope}
                            actions={verificationReplies}
                            runID={attempt.run_id}
                            check={check}
                            checkLine={() => checkLine}
                            checkLabel={sharedTitle === undefined ? title : `${title} · ${sharedTitle}`}
                            builder={builder}
                            nameBuilder={(builder) => formatSenderName("builder", builder.service_key, serviceTitles, singleServiceKey)}
                            open={openedReply === rowKey}
                            onOpen={() => setOpenedReply(rowKey)}
                            onClose={() => setOpenedReply((current) => current === rowKey ? undefined : current)}
                          />
                        )}
                      </li>
                    );
                  })}
                </ul>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

// filterServiceFailureReasons selects the named service, or a service touched
// by the recorded flow when the run did not name a service. Run-wide reasons
// stay in Verify where they do not appear to belong to one service.
function filterServiceFailureReasons(
  reasons: VerificationAttempt["failure_reasons"],
  serviceID: string,
  flowServices?: ReadonlyMap<string, ReadonlySet<string>>,
): VerificationAttempt["failure_reasons"] {
  return reasons.filter((item) => {
    if (item.service_key !== undefined) return item.service_key === serviceID;
    return item.flow_key !== undefined && flowServices?.get(item.flow_key)?.has(serviceID) === true;
  });
}

export type WorkingCopyReview = Extract<BuildWorkerBlocker["blocker"], { kind: "working_copy_review" }>;

// CopyFeedback belongs to the most recent copy action in the open disclosure.
type CopyFeedback = { kind: "copied" | "failed"; label: string } |
  { kind: "manual"; label: string; value: string; opener: HTMLButtonElement };

// The saved checkout uses testwriter.UnshownName for a branch Git returned
// with unprintable bytes. Git branch names cannot contain the marker's spaces.
const unshownBranch = "a name that is not shown";

// BuildCopyReview puts the recheck with its instructions so a changed list
// of saved paths cannot move the action. Only ordinary paths open current files.
export function BuildCopyReview({
  review, targetID, request, workerName, workerRole, checkFor, paused, availability, readAvailability, checking, unconfirmed,
  onCheck, onOpenPath, onBrowse, onMessage, terminal,
}: {
  review: WorkingCopyReview;
  targetID: BuildTargetProgress["target"]["id"];
  request: WorkspaceRequest;
  workerName?: string;
  workerRole: "Builder" | "Tester";
  checkFor?: string;
  paused: boolean;
  availability: WorkspaceActionAvailability;
  readAvailability: WorkspaceActionAvailability;
  checking: boolean;
  // unconfirmed says that Highbay couldn't confirm whether the last Check
  // again ran. It sits with the action it is about.
  unconfirmed?: string;
  onCheck: () => void;
  onOpenPath?: (path: string, opener: HTMLButtonElement) => void;
  onBrowse?: (opener: HTMLButtonElement) => void;
  onMessage?: () => void;
  terminal?: { open: boolean; toggle: (opener: HTMLButtonElement) => void };
}) {
  const busy = availability !== "available";
  const disclosureID = useId();
  const [expanded, setExpanded] = useState(false);
  const [copy, setCopy] = useState<CopyFeedback>();
  const [checkAttempt, setCheckAttempt] = useState(0);
  const reviewHeading = useRef<HTMLHeadingElement>(null);
  const recoverReviewFocus = useFocusOnRemoval(reviewHeading, "#build-stage-detail h2");
  const recoverActionFocus = useFocusOnRemoval(reviewHeading);
  const copyAttempt = useRef(0);
  const { checkout, expected_branch: expectedBranch, commit, paths, path_count: pathCount, ignored_path_count: ignoredCount } = review;
  const detached = checkout.kind === "detached";
  const checkedOutBranch = detached || checkout.name === unshownBranch ? undefined : checkout.name;
  const ordinaryBlocked = pathCount > 0 && (detached || checkout.name !== expectedBranch);
  const incomplete = review.recovery === "incomplete_checkout";
  const staged = review.recovery === "staged_versions";
  const preserveWork = staged ? "Save the listed staged versions, then reconcile the index with the working files."
    : incomplete ? "Save the listed working files and any staged versions in a local backup or stash. Once your work is safe, return the copy to a clean checkout without forcing a switch."
    : ordinaryBlocked ? detached ? "Create a branch and commit, or stash the changes, including new files."
      : "Commit or stash the changes, including new files."
    : undefined;
  const advancesBranch = ignoredCount !== undefined && checkout.kind === "on_branch" && checkout.name === expectedBranch;
  const moveIgnored = ignoredCount === undefined ? undefined
    : `Move the ignored files that block the ${advancesBranch ? "update" : "switch"} out of the working copy.`;
  const instructions = [preserveWork, moveIgnored].filter(Boolean).join(" ");
  const resumeHintID = `${disclosureID}-resume`;
  const heading = staged ? "Staged versions block the branch switch"
    : incomplete ? "The working copy needs recovery" : ignoredCount === undefined
    ? ordinaryBlocked ? "Uncommitted changes block the branch switch" : "Review the working copy"
    : advancesBranch ? "Ignored files block the update"
    : ordinaryBlocked ? "Uncommitted and ignored files block the branch switch" : "Ignored files block the branch switch";
  const folder = displayFilePath(review.folder);
  const details = [
    ...(ignoredCount === undefined ? [{ label: "Working copy folder", value: review.folder, shown: folder, action: "Copy folder" }] : []),
    checkedOutBranch === undefined ? { label: "Checked-out commit", value: commit, shown: commit, action: "Copy commit" }
      : { label: "Checked-out branch", value: checkedOutBranch, shown: displayFilePath(checkedOutBranch), action: "Copy checked-out branch" },
    { label: "Build branch", value: expectedBranch, shown: displayFilePath(expectedBranch), action: "Copy Build branch" },
  ];
  const recovery = copy?.kind === "manual" ? copy : undefined;
  const checkLabel = checkFor === undefined ? undefined
    : checking ? `Checking the copy for ${checkFor}` : `Check again for ${checkFor}`;

  async function copyValue(label: string, value: string, opener: HTMLButtonElement) {
    const attempt = ++copyAttempt.current;
    const previousFocus = opener.ownerDocument.activeElement;
    setCopy(undefined);
    const copied = await writeClipboardText(value);
    if (attempt !== copyAttempt.current || !opener.isConnected) return;
    if (copied) setCopy({ kind: "copied", label });
    else if (canFocusCopyRecovery(opener, previousFocus)) setCopy({ kind: "manual", label, value, opener });
    else setCopy({ kind: "failed", label });
  }

  return <Alert ref={recoverReviewFocus} variant="warning" data-copy-review={review.id}>
    <div className="build-copy-review-lead">
      <h3 ref={reviewHeading} className="build-copy-review-title" data-copy-review-heading="" tabIndex={-1}>
        {heading}
      </h3>
      {workerName === undefined ? null : <p>{workerName}’s copy</p>}
      {instructions === "" ? null : <p>{instructions}{paused ? "" : " Then check again to resume."}</p>}
      {paused ? <p id={resumeHintID}>Resume the build before checking again.</p> : null}
      <div className="workspace-actions">
        <WorkspaceWriteButton variant={paused ? "secondary" : "primary"} busy={checking} busyLabel="Checking…"
          availability={readAvailability} aria-disabled={paused || busy || undefined}
          aria-describedby={paused ? resumeHintID : undefined} aria-label={checkLabel} data-copy-review-check=""
          onClick={() => {
            setCheckAttempt((attempt) => attempt + 1);
            onCheck();
          }}>
          Check again
        </WorkspaceWriteButton>
        {onBrowse === undefined ? null : <Button variant="secondary" availability={readAvailability}
          onClick={(event) => onBrowse(event.currentTarget)}>
          {pathCount > paths.length ? "Browse changed files" : "Browse current files"}
        </Button>}
        {onMessage === undefined ? null : <Button ref={recoverActionFocus} variant="secondary" availability={availability}
          onClick={onMessage}>Message {workerRole}</Button>}
        {terminal === undefined ? null : <Button ref={recoverActionFocus} variant="secondary" availability={availability}
          onClick={(event) => terminal.toggle(event.currentTarget)}>
          {terminal.open ? "Close terminal" : "Open terminal"}
        </Button>}
      </div>
      {unconfirmed === undefined ? null : <p role="status">{unconfirmed}</p>}
    </div>
    <div className="build-copy-evidence">
      {ignoredCount !== undefined && pathCount > 0 ? <h4>{staged ? "Staged versions" : "Uncommitted files"}</h4> : null}
      {ignoredCount === undefined || pathCount > 0 ? <p>
        {pathCount > paths.length ? `${paths.length} of ${pathCount} paths from the last check`
          : `${pathCount} ${pathCount === 1 ? "path" : "paths"} from the last check`}
      </p> : null}
      {paths.length === 0 ? null : <FileReviewRows label="Files from the last check"
        files={paths.map((path, index) => ({ key: String(index), name: displayFilePath(path) }))} availability={readAvailability}
        onOpen={onOpenPath === undefined ? undefined : (key, opener) => onOpenPath(paths[Number(key)], opener)} />}
      {ignoredCount === undefined ? null : <section className="build-copy-evidence-group">
        {pathCount > 0 ? <h4>Ignored files</h4> : null}
        <dl className="build-copy-location">
          <div>
            <dt>Working copy folder</dt>
            <dd><code>{folder}</code> <LinkButton variant="text" onClick={(event) =>
              void copyValue("Working copy folder", review.folder, event.currentTarget)}>Copy folder</LinkButton></dd>
          </div>
        </dl>
        <p>{ignoredCount} ignored {ignoredCount === 1 ? "file" : "files"} from the last check. Other ignored files can stay.</p>
        <IgnoredCollisionPaths key={review.id} targetID={targetID} reviewID={review.id}
          savedCount={ignoredCount} observation={review.observed_at + "/" + checkAttempt} request={request}
          operation={advancesBranch ? "update" : "branch switch"}
          availability={readAvailability} paused={paused} checking={checking} returnFocusTo={reviewHeading} />
        {copy?.label === "Working copy folder" && copy.kind !== "manual" ?
          <p role="status">{copy.kind === "copied" ? "Copied working copy folder." : "Couldn't copy working copy folder. Try again."}</p> : null}
      </section>}
      <LinkButton variant="text" data-copy-review-disclosure="" aria-controls={disclosureID} aria-expanded={expanded} onClick={() => {
        if (ignoredCount === undefined) {
          copyAttempt.current++;
          setCopy(undefined);
        }
        setExpanded(!expanded);
      }}>{ignoredCount === undefined ? "Folder and branches" : detached ? "Commit and branch" : "Branches"}</LinkButton>
      <div id={disclosureID} hidden={!expanded}>
        {checkedOutBranch === undefined && !detached ? <p>The checked-out branch name is unavailable.</p> : null}
        <dl className="build-copy-location">
          {details.map(({ label, shown, value, action }) => <div key={label}>
            <dt>{label}</dt>
            <dd><code>{shown}</code> <LinkButton variant="text" onClick={(event) =>
              void copyValue(label, value, event.currentTarget)}>{action}</LinkButton></dd>
          </div>)}
        </dl>
        {copy?.kind === "copied" && (ignoredCount === undefined || copy.label !== "Working copy folder") ? <p role="status">Copied {copy.label.toLowerCase()}.</p> : null}
        {copy?.kind === "failed" && (ignoredCount === undefined || copy.label !== "Working copy folder") ? <p role="status">Couldn't copy {copy.label.toLowerCase()}. Try again.</p> : null}
      </div>
    </div>
    <CopyRecoveryDialog id={`${disclosureID}-copy`} title="Copy checkout value" label={recovery?.label ?? "Checkout value"}
      text={recovery?.value} opener={recovery?.opener} onClose={() => setCopy(undefined)} />
  </Alert>;
}

// BuildDetailPane displays the selected stage row inside the fixed-height detail surface.
export function BuildDetailPane({
  projectName, selectedRow, targetID, workerActions, phase, paused, offline, busy, availability, nowMs,
  allReady = false, loadingSlices = false, preparationSteps, services,
  testerStatus, prepareTests, testerRecovery, testerRole, testerActivity, testerReport, testerBlocker, verification, verificationReplies, autoVerifyFailure, hasRecovery,
  serviceTitles, flowLabels, flowServices, singleServiceKey, verdict, testFeedback,
  onNavigate, onFocusAgent, onReviewFiles, onVerifyNow, onApproveStartup, onMessageTester, onOpenRow, serviceStartup, startupAction,
  startupChanges,
}: BuildDetailPaneProps) {
  if (selectedRow === undefined) {
    return <p className="build-detail-note">{loadingSlices ? "Loading build progress…" : "Preparing build workspace…"}</p>;
  }

  const rowDescription = `build-tab-description-${selectedRow.key}`;
  const setupStopped = phase === "setup_blocked";
  // Persistent repair cause: keep the failed attempt that triggered repair visible
  // on both Verify and active repair service panes so failures never vanish mid-repair.
  const activeFailureAttempt: VerificationAttempt | undefined =
    verification?.repair_attempt ??
    (verification?.latest_attempt.state === "failed" || verification?.latest_attempt.state === "not_completed"
      ? verification.latest_attempt
      : undefined);
  // A checked service and accepted tests both say what verification does next.
  const checkedStatusNote = phase === "review_ready"
    ? undefined
    : phase === "verifying"
      ? "Verification is running."
      : phase === "verification_failed"
        ? "Verification failed."
        : "Ready for verification.";

  if (selectedRow.kind === "prepare") {
    return <>
      <div className="build-detail-head">
        <div className="build-detail-title">
          <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
          <h2 tabIndex={-1} aria-describedby={rowDescription}>Build setup</h2>
        </div>
      </div>
      {paused || offline || setupStopped ? null : (
        <p className="build-detail-note">Your agreement is saved. Highbay is preparing working copies and build agents automatically.</p>
      )}
      <ProgressChecklist
        steps={preparationSteps.map((step) => ({
          title: step.label,
          status: step.status === "active" ? "in_progress" : step.status,
        }))}
        animate={!offline && !paused && !setupStopped}
      />
    </>;
  }

  if (selectedRow.kind === "service") {
    const service = services.find((item) => `service:${item.id}` === selectedRow.key);
    if (service === undefined) return null;
    const role = service.builder;
    // Pin Builder attribution to this slice's own service key so a shared Builder moving
    // to another service never re-labels a completed slice.
    const workerLabel = formatSenderName("builder", service.id, serviceTitles, singleServiceKey);
    // A worker waiting for the person says why in the last row of its detail,
    // beside Open terminal when it has one, so the reason appearing or
    // clearing moves nothing above it. The recovery banner names stopped and
    // unavailable workers.
    const wait = service.checked ? undefined : workerWait(service.blocker);
    const reviewFiles = onReviewFiles === undefined || serviceFilesSource(service) === undefined
      ? undefined : () => onReviewFiles(service.id);
    const blockerText = service.blocker !== undefined && !(hasRecovery && isStartableBlocker(service.blocker))
      ? describeWorkerBlocker(service.blocker, serviceTitles)
      : undefined;
    const serviceFailureAttempt = phase === "repairing" && activeFailureAttempt !== undefined
      ? {
          ...activeFailureAttempt,
          failure_reasons: filterServiceFailureReasons(activeFailureAttempt.failure_reasons, service.id, flowServices),
        }
      : undefined;
    return <>
      <div className="build-detail-head">
        <div className="build-detail-title">
          <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
          <h2 tabIndex={-1} aria-describedby={rowDescription}>
            {service.address === undefined
              ? service.title
              : <WorkspaceLink variant="quiet" address={service.address} onNavigate={onNavigate}>{service.title}</WorkspaceLink>}
          </h2>
        </div>
      </div>
      {service.copyUpdate}
      {role === undefined ? null : (
        <div className="build-detail-worker">
          <RoleAvatar role="builder" />
          {onFocusAgent === undefined ? (
            <span className="build-detail-worker-name">{workerLabel}</span>
          ) : (
            <LinkButton variant="quiet" onClick={(event) => onFocusAgent(role, event.currentTarget)}>{workerLabel}</LinkButton>
          )}
          {!service.checked && role.availability === "connected" ? <span className="build-detail-model">in your session</span> : null}
        </div>
      )}
      {service.checked ? (
        role !== undefined && checkedStatusNote === undefined ? null : (
          <p className="build-detail-note">
            Checked by {workerLabel}.{checkedStatusNote === undefined ? null : ` ${checkedStatusNote}`}
          </p>
        )
      ) : <>
        {blockerText === undefined ? null : <p className="build-detail-note">{blockerText}</p>}
        {serviceFailureAttempt === undefined ? null : serviceFailureAttempt.failure_reasons.length > 0 ? (
          <VerificationAttemptSummary
            attempt={serviceFailureAttempt}
            label={`Failure from Run #${serviceFailureAttempt.number}`}
            tone="failed"
            nowMs={nowMs}
            showAge={false}
            serviceTitles={serviceTitles}
            flowLabels={flowLabels}
            verificationReplies={verificationReplies}
            singleServiceKey={singleServiceKey}
          />
        ) : verdict?.kind === "verdict" ? (
          <p className="build-detail-note">
            See the full report for Run #{serviceFailureAttempt.number}.{" "}
            <WorkspaceLink variant="accent" address={{
              kind: "verdict", id: verdict.id, runID: serviceFailureAttempt.run_id,
            }} onNavigate={onNavigate}>Review result</WorkspaceLink>
          </p>
        ) : null}
        {service.conflicts.length === 0 ? null : (
          <Alert variant="warning" role="alert">
            <p>Conflicting files to resolve:</p>
            <ul className="build-conflicts" aria-label="Conflicting files">
              {service.conflicts.map((file) => <li key={file}><code>{displayFilePath(file)}</code></li>)}
            </ul>
          </Alert>
        )}
      </>}
      {service.activity === undefined ? <>
        {reviewFiles === undefined ? null : (
          <div className="workspace-actions">
            <Button variant="secondary" availability={availability} onClick={reviewFiles}>Review files</Button>
          </div>
        )}
        {wait === undefined ? null : <p className="build-detail-note">{describeWorkerWait(wait, false, serviceTitles)}</p>}
      </> : (
        <BuildWorkerControls role={role} activity={service.activity} actions={workerActions} wait={wait}
          availability={availability} serviceTitles={serviceTitles} onReviewFiles={reviewFiles}>
          {service.report === undefined ? null : (
            <BuildWorkerReport report={describeWorkerReport(role, service.report, targetID, serviceTitles)}
              label="Builder checklist" offline={offline} />
          )}
        </BuildWorkerControls>
      )}
    </>;
  }

  if (selectedRow.kind === "tests" && testerStatus !== undefined) {
    const wait = testerStatus.ready ? undefined : workerWait(testerBlocker);
    const testerReportView = testerReport === undefined ? undefined
      : describeWorkerReport(testerRole, testerReport, targetID, serviceTitles);
    return (
      <BuildTestsDetail
        projectName={projectName}
        statusMark={<BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />}
        rowDescription={rowDescription}
        testerStatus={testerStatus}
        prepareTests={prepareTests}
        testerRecovery={testerRecovery}
        testerRole={testerRole}
        testerActivity={testerActivity}
        testerBlocker={testerBlocker}
        hasWorkerReport={testerReportView?.hasContent === true}
        hasRecovery={hasRecovery}
        paused={paused}
        availability={availability}
        checkedStatusNote={checkedStatusNote}
        serviceTitles={serviceTitles}
        testFeedback={testFeedback}
        onFocusAgent={onFocusAgent}
        onMessageTester={workerActions === undefined ? undefined : (role) => workerActions.message(role)}
        workerControls={testerActivity === undefined ? undefined : (
          <BuildWorkerControls role={testerRole} activity={testerActivity} actions={workerActions} wait={wait}
            availability={availability} serviceTitles={serviceTitles}>
            {testerReportView === undefined ? null : (
              <BuildWorkerReport report={testerReportView} label="Tester checklist" offline={offline} />
            )}
          </BuildWorkerControls>
        )}
      />
    );
  }

  // Verify detail pane: Completion Hero, live attempt, persistent repair cause, or calm waiting.
  const latest = verification?.latest_attempt;
  const repair = verification?.repair_attempt;
  const startup = paused ? undefined : serviceStartup?.progress;
  const startupReview = startup?.state === "first_review" || startup?.state === "update_review" ? startup : undefined;
  const blocked = startupReview === undefined ? currentStartupFailure(phase, latest) : undefined;
  const retryStartup = startupAction === "retry";
  const approveStartup = startupAction === "review";
  // A repair can wait on the person: name only the workers whose terminal or
  // session waits for them, and open each row that says why and holds the action.
  const waits = [
    ...services.flatMap(({ id, title, blocker }) =>
      blocker?.blocker.kind === "needs_attention" ? [{ worker: blocker.worker, key: `service:${id}`, title }] : []),
    ...(testerBlocker?.blocker.kind === "needs_attention"
      ? [{ worker: testerBlocker.worker, key: "tests", title: "Acceptance tests" }]
      : []),
  ];
  const waitingNote = describeWorkersWaiting(waits.map(({ worker }) => worker), serviceTitles);
  // The failed attempt shown below can also count required tests the suite
  // left out. Builders repair any reported failure first.
  const failedAttempt = phase === "review_ready" ? undefined
    : repair ?? (blocked === undefined && latest?.state === "failed" ? latest : undefined);
  const missingCount = failedAttempt?.missing_required_test_count;
  const missingOnly = failedAttempt !== undefined && attemptMissingTestsOnly(failedAttempt);
  const missingLabel = missingCount === 1 ? "1 required test is missing" : `${missingCount} required tests are missing`;
  const missingFact = missingCount === undefined || missingOnly ? null : (
    <p className="build-detail-note">
      {missingCount === 1 ? "1 required test is also missing." : `${missingCount} required tests are also missing.`}
    </p>
  );
  // The page promises no Tester work it cannot see. A reused project suite
  // reads no Tester status until Highbay saves the Tester's assignment, and
  // that save can fail. Tests a Tester already wrote get no new assignment: a
  // running Tester can take the person's request, a Tester reported ended
  // cannot, and otherwise the page states only what approval requires.
  const missingNoun = missingCount === undefined ? undefined : missingTestsNoun(missingCount);
  const missingAfterRepair = missingNoun === undefined || missingOnly ? "" : ` After these repairs, the ${missingNoun} must pass too.`;
  const acceptedTests = testerStatus?.state === "accepted";
  const askTester = acceptedTests && testerTakesMessage(testerRole, testerStatus, paused, testerRecovery !== undefined) &&
    onMessageTester !== undefined;
  const missingOnlyNext = missingNoun === undefined ? "" : `Every check that ran passed. ${askTester
    ? `Ask the Tester to add the ${missingNoun} and submit again.`
    : acceptedTests && testerRole?.agent_state.type === "idle" && testerRole.agent_state.value.session === "stopped"
      ? `The Tester’s session has ended. The ${missingNoun} must pass before approval.`
      : `The ${missingNoun} must pass before approval.`}`;
  const waitingActions = onOpenRow === undefined ? null : waits.map(({ key, title }) => (
    <React.Fragment key={key}>
      {" "}<LinkButton variant="text" onClick={() => onOpenRow(key)}>Open {title}</LinkButton>
    </React.Fragment>
  ));
  return <>
    <div className="build-detail-head section-heading">
      <div className="build-detail-title">
        <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
        <h2 tabIndex={-1} aria-describedby={rowDescription}>Verify</h2>
      </div>
      {phase !== "review_ready" && blocked === undefined && verdict !== undefined &&
          (latest?.state === "failed" || latest?.state === "not_completed" || repair !== undefined) ? (
        <WorkspaceLink variant="accent" address={verdict} onNavigate={onNavigate}>Review result <Icon name="arrow" /></WorkspaceLink>
      ) : null}
      {startupAction === undefined ? null : <Badge variant="warning">Needs you</Badge>}
    </div>
    {startupReview === undefined ? null : (
      <ServiceStartupReviewCard review={startupReview} changes={startupChanges} busy={busy || offline} serviceTitles={serviceTitles}
        onApprove={approveStartup ? onApproveStartup : undefined} onMessageTester={approveStartup ? onMessageTester : undefined} />
    )}
    {startup?.state === "preparing" ? (
      <p className="build-detail-note">The Tester is preparing how to start your services.</p>
    ) : null}
    {blocked === undefined ? null : (
      <StartupRecovery failure={blocked} approved={serviceStartup?.progress.state === "approved"
        ? serviceStartup.progress : undefined} serviceTitles={serviceTitles}
        disabled={busy || offline} retry={retryStartup ? onVerifyNow : undefined}
        messageTester={retryStartup ? onMessageTester : undefined} />
    )}
    {phase === "review_ready" ? (
      <section className="build-hero" aria-label="Build verified">
        <div className="build-hero-head">
          <BuildStatusMark status="done" animated={false} />
          <strong>
            {latest !== undefined && latest.number > 1
              ? `Verification passed on Run #${latest.number}`
              : "Verification passed"}
          </strong>
        </div>
        {verdict === undefined ? null : (
          <>
            <p className="build-detail-note">Open the result to see which checks passed.</p>
            <div className="workspace-actions">
              <WorkspaceLink variant="primary" address={verdict} onNavigate={onNavigate}>
                Review result <Icon name="arrow" />
              </WorkspaceLink>
            </div>
          </>
        )}
      </section>
    ) : null}
    {latest?.state === "running" ? (
      <VerificationAttemptSummary
        attempt={latest}
        label={latest.progress?.value.stage === "startup"
          ? "Starting services"
          : startup?.state === "approved" && latest.progress?.value.stage === "suite"
            ? "Running tests" : `Running verification · Run #${latest.number}`}
        tone="active"
        nowMs={nowMs}
        serviceTitles={serviceTitles}
        flowLabels={flowLabels}
      />
    ) : null}
    {repair !== undefined && phase !== "review_ready" ? (
      <VerificationAttemptSummary
        attempt={repair}
        label={latest?.state === "running"
          ? `Run #${repair.number} failed · Verifying the fix`
          : `Run #${repair.number} failed`}
        tone="failed"
        nowMs={nowMs}
        serviceTitles={serviceTitles}
        flowLabels={flowLabels}
        verificationReplies={verificationReplies}
        singleServiceKey={singleServiceKey}
      />
    ) : blocked === undefined && latest !== undefined &&
        (latest.state === "failed" || latest.state === "not_completed") ? (
      <VerificationAttemptSummary
        attempt={latest}
        label={missingOnly
          ? missingLabel : latest.state === "not_completed"
          ? `Verification did not finish · Run #${latest.number}`
          : `Run #${latest.number} failed`}
        tone="failed"
        nowMs={nowMs}
        serviceTitles={serviceTitles}
        flowLabels={flowLabels}
        verificationReplies={verificationReplies}
        singleServiceKey={singleServiceKey}
      />
    ) : null}
    {missingFact}
    {!paused && phase === "verification_failed" ? (
      <p className="build-detail-note">
        {missingOnly ? missingOnlyNext : `Highbay sends these failures to the Builders for repair.${missingAfterRepair}`}
        {waitingNote === undefined ? null : ` ${waitingNote}`}
        {waitingActions}
        {missingOnly && askTester ? <>{" "}<LinkButton variant="text" onClick={onMessageTester}>Message Tester</LinkButton></> : null}
      </p>
    ) : null}
    {!paused && phase === "repairing" ? (
      <p className="build-detail-note">
        {waitingNote === undefined ? null : `${waitingNote} `}
        Highbay will run verification again once the updated services are checked.{missingAfterRepair}
        {waitingActions}
      </p>
    ) : null}
    {autoVerifyFailure !== undefined && !hasRecovery && phase !== "review_ready" ? (
      <Alert variant="warning" role="alert">
        <p>Automatic verification could not start: {autoVerifyFailure.reason}</p>
        {onVerifyNow === undefined ? null : (
          <WorkspaceWriteButton variant="primary" disabled={busy} onClick={onVerifyNow}>Run verification now</WorkspaceWriteButton>
        )}
      </Alert>
    ) : null}
    {startupReview === undefined && startup?.state !== "preparing" &&
      phase !== "review_ready" && phase !== "verification_unreadable" &&
      latest === undefined && repair === undefined && autoVerifyFailure === undefined ? (
      // An otherwise empty Verify says when verification runs; a paused build
      // starts nothing until the person resumes it.
      <p className="build-detail-note">
        {allReady
          ? `${testerStatus === undefined ? "All services are checked."
            : "All services are checked and acceptance tests are accepted."} ${paused
            ? "Verification runs automatically after you resume." : "Verification is starting automatically."}`
          : `${paused ? "After you resume, verification" : "Verification"} runs automatically once every service is checked${
            testerStatus === undefined ? "" : " and acceptance tests are accepted"}.`}
      </p>
    ) : null}
  </>;
}

// StartupRecovery shows where a run stopped and what Retry will run next.
function StartupRecovery({ failure, approved, serviceTitles, disabled, retry, messageTester }: {
  failure: NonNullable<VerificationAttempt["startup_failure"]>;
  approved?: Extract<NonNullable<BuildTargetProgress["service_startup"]>["progress"], { state: "approved" }>;
  serviceTitles?: ReadonlyMap<string, string>;
  disabled: boolean;
  retry?: () => void;
  messageTester?: () => void;
}) {
  const serviceNames = approved === undefined ? [] : Object.keys(approved.review.setup.services)
    .map((key) => serviceTitles?.get(key) ?? key);
  const resource = failure.resource_kind === "service"
    ? serviceTitles?.get(failure.resource) ?? failure.resource : failure.resource;
  return <section className="startup-review" aria-labelledby="startup-review-heading">
    <h3 id="startup-review-heading" data-service-startup-review="" tabIndex={-1}>Service startup stopped</h3>
    <ol className="startup-recovery-steps" role="list" aria-label="Verification steps">
      <li>
        <strong>Start {failure.resource_kind === "dependency" ? "local " : ""}{resource}</strong>
        <Alert variant="warning" role="alert">
          <p>{startupFailureText(failure, resource)}</p>
          {retry === undefined ? null : <WorkspaceWriteButton variant="primary" disabled={disabled} onClick={retry}>Retry startup</WorkspaceWriteButton>}
        </Alert>
      </li>
      {failure.resource_kind === "dependency" && serviceNames.length > 0 ? <li>
        <span>Start {serviceNames.length} {serviceNames.length === 1 ? "service" : "services"}</span>
        <span className="startup-field-source">{new Intl.ListFormat("en").format(serviceNames)}</span>
      </li> : null}
      <li>Run {failure.scenario_total} {failure.scenario_total === 1 ? "scenario" : "scenarios"}</li>
      <li>Check what the scenarios prove</li>
    </ol>
    {retry === undefined && messageTester === undefined ? null : <div className="startup-recovery-foot">
      {approved === undefined || retry === undefined ? null : <p className="build-detail-note">
        Retry uses this same Build and the service startup you approved at <time dateTime={approved.approved_at}>{
          new Intl.DateTimeFormat("en", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date(approved.approved_at))
        }</time>.
      </p>}
      {messageTester === undefined ? null :
        <Button variant="secondary" disabled={disabled} onClick={messageTester}>Ask the Tester for changes</Button>}
    </div>}
  </section>;
}

// startupFailureText names the resource and the action that can restore it.
function startupFailureText(
  failure: NonNullable<VerificationAttempt["startup_failure"]>,
  name: string,
): string {
  switch (failure.cause) {
    case "container_engine_unavailable": return `${name} couldn’t start. Open Docker, then retry startup.`;
    case "port_refused": return `Highbay couldn’t assign a port for ${name}. Retry startup to allocate a new port.`;
    case "readiness_timeout": return `${name} didn’t become ready in time. Check the service and retry startup.`;
    case "process_failed": return `${name} couldn’t start. Ask the Tester to check the setup or retry startup.`;
  }
}

// BuildWorkerControls holds the selected worker's actions with that agent:
// Message and any restart above, then its report when it has one to show, then
// Open terminal in the last row. While the agent waits for the person, the
// reason sits beside Open terminal, or is the last line without one. A
// working Builder's row also offers Review files.
function BuildWorkerControls({ role, activity, actions, wait, availability, serviceTitles, onReviewFiles, children }: {
  role?: TeamRoleState;
  activity: WorkspaceAgentActivity;
  actions?: BuildWorkerActions;
  wait?: WorkerWait;
  availability: WorkspaceActionAvailability;
  serviceTitles?: ReadonlyMap<string, string>;
  onReviewFiles?: () => void;
  children?: React.ReactNode;
}) {
  const { state } = activity;
  const unconfirmed = role === undefined ? undefined : actions?.unconfirmedLaunch?.(role.role, role.service_key);
  const launch = unconfirmed?.kind === role?.launch_action.type ? unconfirmed : undefined;
  const name = role === undefined ? undefined : formatSenderName(role.role, role.service_key, serviceTitles);
  const restart = role === undefined || name === undefined ? undefined
    : launch?.kind === "restart" ? "Restart" : agentActivityRestartLabel(role, name);
  const needsTerminal = restart === undefined && role?.agent_state.type === "needs_terminal_input" && role.agent_state.value.terminal === "managed";
  const messageable = role !== undefined && actions !== undefined;
  return <>
    {launch === undefined || name === undefined ? null : (
      <Alert variant="warning" role="status">{unconfirmedLaunchMessage(launch, name)}</Alert>
    )}
    {!messageable && onReviewFiles === undefined ? null : (
      <div className="workspace-actions">
        {role === undefined || actions === undefined ? null : <>
          <Button variant="secondary" availability={availability} onClick={() => actions.message(role)}>Message</Button>
          {restart !== undefined ? (
            <WorkspaceWriteButton variant="secondary" availability={availability} disabled={actions.restarting}
              data-activity-recovery="" onClick={() => actions.restart(role)}>{restart}</WorkspaceWriteButton>
          ) : null}
        </>}
        {onReviewFiles === undefined ? null : (
          <Button variant="secondary" availability={availability} onClick={onReviewFiles}>Review files</Button>
        )}
      </div>
    )}
    {children}
    {state.type === "stopped" || !role?.has_terminal || actions === undefined ? (
      wait === undefined ? null : <p className="build-detail-note">{describeWorkerWait(wait, false, serviceTitles)}</p>
    ) : (
      <div className="workspace-actions">
        <Button variant="secondary" availability={availability} data-activity-recovery={needsTerminal ? "" : undefined}
          onClick={(event) => actions.terminal(role, event.currentTarget)}>
          {actions.visibleTerminal === role.handle ? "Close terminal" : role.agent_state.type === "needs_terminal_input" ? "Respond" : "Open terminal"}
        </Button>
        {wait === undefined ? null : <span className="build-detail-note">{describeWorkerWait(wait, true, serviceTitles)}</span>}
      </div>
    )}
  </>;
}

// describeWorkerReport computes the dated history line, checklist steps, and
// whether BuildWorkerReport renders visible evidence so BuildDetailPane and
// BuildWorkerReport share one owner for report visibility.
function describeWorkerReport(
  role: TeamRoleState | undefined,
  activity: WorkspaceAgentActivity,
  targetID: string | undefined,
  serviceTitles?: ReadonlyMap<string, string>,
) {
  const { state } = activity;
  const working = role?.agent_state.type === "working";
  const scope: WorkspaceActivity["subject"] = targetID === undefined ? { type: "project", value: {} } : { type: "build", value: targetID };
  // A dated report keeps its checklist under the line that dates it.
  const steps = state.type === "current" ? state.value.steps : state.type === "reported" ? state.value.last_report.steps : undefined;
  const lastReport = state.type === "reported"
    ? agentReportHeading(state.value.last_report, scope, true, [], serviceTitles)
    : agentReportHistoryLine(state, scope, [], serviceTitles);
  const milestones = role?.milestones;
  const hasContent = lastReport !== undefined ||
    (steps !== undefined && steps.length > 0) ||
    (milestones !== undefined && milestones.length > 0);
  return { state, working, steps, lastReport, milestones, hasContent };
}

// BuildWorkerReport shows the worker's latest report: the line that dates it
// and its checklist, or the agent's recorded milestones without one.
function BuildWorkerReport({ report, label, offline }: {
  report: ReturnType<typeof describeWorkerReport>;
  label: string;
  offline: boolean;
}) {
  const { state, working, steps, lastReport, milestones } = report;
  return <>
    {lastReport === undefined ? null : (
      <p className="build-detail-note">{state.type === "stopped" ? "Stopped · " : null}{lastReport}</p>
    )}
    {steps === undefined ? null : <ProgressChecklist label={label} steps={steps} milestones={milestones} animate={!offline && working} />}
    {steps !== undefined || milestones === undefined || milestones.length === 0 ? null : <ProgressChecklist label={label} steps={[]} milestones={milestones} animate={!offline && working} />}
  </>;
}
