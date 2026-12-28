// Renders the Build Acceptance tests detail panel, including stopped
// pre-report test preparation strictly from TestPreparationRecovery without
// labeling a never-run check "Last test check." or parsing English step prose.
import React, { useId, useRef, useState } from "react";
import type {
  BuildWorkerBlocker, TeamRoleState, TestPreparationRecovery, WorkspaceAgentActivity,
} from "../../types";
import type { WorkspaceActionAvailability } from "../../workspace-route";
import {
  describeWorkerBlocker, describeWorkerWait, isStartableBlocker, testerTakesMessage, workerWait,
  type BuildStageListItem, type BuildTesterStatus,
} from "./build-model";
import {
  Button, CopyRecoveryDialog, Icon, LinkButton, RoleAvatar, WorkspaceWriteButton,
  canFocusCopyRecovery, useFocusOnRemoval, writeClipboardText,
} from "../../ui";

const highbayUpdateGuideURL =
  "https://github.com/goadesign/highbay/blob/main/docs/REFERENCE.md#highbay-update";

// BuildPrepareTestsAction binds the Acceptance tests row's Prepare tests again
// button to the active target and failed preparation attempt.
export interface BuildPrepareTestsAction {
  busy?: boolean;
  unconfirmed?: string;
  run: () => void;
}

// CopyFeedback belongs to the most recent Copy command press in this block.
type CopyFeedback = { kind: "copied" | "failed" } |
  { kind: "manual"; value: string; opener: HTMLButtonElement };

// BuildTestsDetail renders the Acceptance tests stage detail panel and keeps
// keyboard focus on its heading if Prepare tests again unmounts after retry.
export function BuildTestsDetail({
  projectName, statusMark, rowDescription, testerStatus, prepareTests, testerRecovery, testerRole,
  testerActivity, testerBlocker, hasRecovery, paused, offline, busy, availability,
  checkedStatusNote, serviceTitles, testFeedback, onFocusAgent, onMessageTester, workerControls,
}: {
  projectName?: string;
  statusMark: React.ReactNode;
  rowDescription: string;
  testerStatus: BuildTesterStatus;
  prepareTests?: BuildPrepareTestsAction;
  testerRecovery?: React.ReactNode;
  testerRole?: TeamRoleState;
  testerActivity?: WorkspaceAgentActivity;
  testerBlocker?: BuildWorkerBlocker;
  hasRecovery: boolean;
  paused: boolean;
  offline: boolean;
  busy: boolean;
  availability: WorkspaceActionAvailability;
  checkedStatusNote?: string;
  serviceTitles?: ReadonlyMap<string, string>;
  testFeedback?: React.ReactNode;
  onFocusAgent?: (role: TeamRoleState, opener: HTMLButtonElement) => void;
  onMessageTester?: (role: TeamRoleState) => void;
  workerControls?: React.ReactNode;
  selectedRow?: BuildStageListItem;
}) {
  const testsHeading = useRef<HTMLHeadingElement>(null);
  const recoverTestsFocus = useFocusOnRemoval(testsHeading);
  const role = testerRole;
  // As for a Builder, a waiting Tester says why in its terminal row.
  const wait = testerStatus.ready ? undefined : workerWait(testerBlocker);
  const blockerText = testerBlocker !== undefined && !(hasRecovery && isStartableBlocker(testerBlocker))
    ? describeWorkerBlocker(testerBlocker, serviceTitles)
    : undefined;

  return <>
    <div className="build-detail-head">
      <div className="build-detail-title">
        {statusMark}
        <h2 ref={testsHeading} tabIndex={-1} aria-describedby={rowDescription}>Acceptance tests</h2>
      </div>
    </div>
    {role === undefined ? null : (
      <div className="build-detail-worker">
        <RoleAvatar role="test_writer" />
        {onFocusAgent === undefined ? (
          <span className="build-detail-worker-name">Tester</span>
        ) : (
          <LinkButton variant="quiet" onClick={(event) => onFocusAgent(role, event.currentTarget)}>Tester</LinkButton>
        )}
        {!testerStatus.ready && role.availability === "connected" ? <span className="build-detail-model">in your session</span> : null}
      </div>
    )}
    {testerRecovery}
    {testerStatus.ready ? (
      <p className="build-detail-note">
        Acceptance tests are accepted.{checkedStatusNote === undefined ? null : ` ${checkedStatusNote}`}
      </p>
    ) : testerStatus.preparation !== undefined ? <>
      <TestPreparationSection
        projectName={projectName}
        preparation={testerStatus.preparation}
        reason={testerStatus.detail}
        step={testerStatus.step}
        hasNotice={testerRecovery !== undefined}
        paused={paused}
        hasRecovery={hasRecovery}
        availability={availability}
        prepareTests={prepareTests}
        recoverFocus={recoverTestsFocus}
      />
      {blockerText === undefined ? null : <p className="build-detail-note">{blockerText}</p>}
      {testFeedback}
    </> : <>
      {testerStatus.detail === undefined ? null : (
        <p className="build-detail-note build-detail-technical">
          {testerStatus.state === "could_not_run" ? <><strong>Last test check.</strong>{" "}</> : null}
          {testerStatus.detail}
        </p>
      )}
      {/* A notice in this row already holds the next step and its controls. */}
      {testerStatus.step === undefined || testerRecovery !== undefined ? null : (
        <p className="build-detail-note">{testerStatus.step}</p>
      )}
      {blockerText === undefined ? null : <p className="build-detail-note">{blockerText}</p>}
      {testFeedback}
    </>}
    {testerActivity === undefined ? <>
      {/* A Tester with no activity listed for this build keeps the row's Message while a
          message reaches it: a live session, or a stopped Tester that owes work or is asked
          for a new report while no notice here holds the check. Paused builds use Resume. */}
      {onMessageTester === undefined || testerStatus.ready ||
        !testerTakesMessage(role, testerStatus, paused, testerRecovery !== undefined) ? null : (
        <div className="workspace-actions">
          <Button variant="secondary" disabled={offline || busy} onClick={() => onMessageTester(role)}>Message</Button>
        </div>
      )}
      {wait === undefined ? null : <p className="build-detail-note">{describeWorkerWait(wait, false, serviceTitles)}</p>}
    </> : workerControls}
  </>;
}

// TestPreparationSection presents what stopped, any manual fix, the in-place
// retry control when offered, technical details and optional local diagnosis
// behind a closed disclosure, or pre-v0.5.0 upgrade guidance with zero
// project-reset or Set aside prompts.
function TestPreparationSection({
  projectName, preparation, reason, step, hasNotice, paused, hasRecovery, availability, prepareTests, recoverFocus,
}: {
  projectName?: string;
  preparation: TestPreparationRecovery;
  reason?: string;
  step?: string;
  hasNotice: boolean;
  paused: boolean;
  hasRecovery: boolean;
  availability: WorkspaceActionAvailability;
  prepareTests?: BuildPrepareTestsAction;
  recoverFocus: React.RefCallback<HTMLElement>;
}) {
  const { next, repair } = preparation;
  const dependencyDownload = repair.kind === "dependency_download";
  // For dependency_download, lead with a short human reason and what to check
  // before retrying; keep verbatim server reason (full commit hashes) and the
  // optional local command tucked inside a closed accessible disclosure.
  const leadReason = dependencyDownload ? (
    <p className="build-detail-note">Highbay couldn’t download the Go dependencies for the acceptance tests.</p>
  ) : reason === undefined ? null : (
    <p className="build-detail-note build-detail-technical">{reason}</p>
  );
  const dependencyGuidance = !dependencyDownload ? null : (
    <p className="build-detail-note">
      {next.action === "prepare_again"
        ? "Check network access, Go proxy or private-module settings (such as GOPROXY, GOPRIVATE, .netrc, or go env -w), and the Go version where Highbay runs, then try again."
        : next.action === "resume_first"
          ? "Check network access, Go proxy or private-module settings (such as GOPROXY, GOPRIVATE, .netrc, or go env -w), and the Go version where Highbay runs. Resume the build first; once resumed, you can prepare tests again from this row."
          : "Check network access, Go proxy or private-module settings (such as GOPROXY, GOPRIVATE, .netrc, or go env -w), and the Go version where Highbay runs."}
    </p>
  );
  const projectScope = projectName === undefined || projectName === "" ? "this project" : projectName;
  const workingCopyNote = repair.kind === "working_copy" ? (
    <p className="build-detail-note">
      Make sure the test module in the Tester’s working copy (<code>{repair.folder}</code> in {projectScope}) can be written and the disk has free space.
    </p>
  ) : null;
  const dependencyDetails = dependencyDownload ? (
    <TestDependencyDetails projectName={projectName} reason={reason} folder={repair.folder} command={repair.command} />
  ) : null;

  switch (next.action) {
    case "prepare_again":
      return <>
        {leadReason}
        {dependencyGuidance}
        {workingCopyNote}
        {prepareTests === undefined ? null : (
          <div className="workspace-actions">
            <WorkspaceWriteButton ref={recoverFocus}
              variant={paused || hasRecovery ? "secondary" : "primary"}
              availability={availability}
              busy={prepareTests.busy}
              busyLabel="Starting preparation…"
              onClick={prepareTests.run}>
              Prepare tests again
            </WorkspaceWriteButton>
          </div>
        )}
        {prepareTests?.unconfirmed === undefined ? null : (
          <p className="build-detail-note" role="status">{prepareTests.unconfirmed}</p>
        )}
        {dependencyDetails}
      </>;
    case "resume_first":
      return <>
        {leadReason}
        {dependencyGuidance}
        {workingCopyNote}
        {dependencyDownload ? null : (
          <p className="build-detail-note">Resume the build first. Once resumed, you can prepare tests again from this row.</p>
        )}
        {dependencyDetails}
      </>;
    case "confirm_stopped":
      return <>
        {leadReason}
        {hasNotice || step === undefined ? null : <p className="build-detail-note">{step}</p>}
      </>;
    case "earlier_version":
      return <>
        {leadReason}
        <p className="build-detail-note">
          {step ?? "An earlier Highbay version saved this failure, so this version cannot prepare the tests again on this build."}{" "}
          <a className="adoption-policies" href={highbayUpdateGuideURL}
            target="_blank" rel="noopener noreferrer">
            Update guidance
          </a>
        </p>
      </>;
    default: {
      const exhaustive: never = next;
      return exhaustive;
    }
  }
}

// TestDependencyDetails keeps exact server failure evidence and the optional
// local Go module download check behind a closed accessible disclosure so the
// recovery screen stays scannable while offering copyable local diagnostics.
function TestDependencyDetails({
  projectName, reason, folder, command,
}: {
  projectName?: string;
  reason?: string;
  folder: string;
  command: string;
}) {
  const detailsID = useId();
  const [open, setOpen] = useState(false);
  const [copy, setCopy] = useState<CopyFeedback>();
  const copyAttempt = useRef(0);
  const recovery = copy?.kind === "manual" ? copy : undefined;
  const projectPossessive = projectName === undefined || projectName === "" ? "this project’s" : `${projectName}’s`;

  async function copyCommand(opener: HTMLButtonElement) {
    const attempt = ++copyAttempt.current;
    const previousFocus = opener.ownerDocument.activeElement;
    setCopy(undefined);
    const copied = await writeClipboardText(command);
    if (attempt !== copyAttempt.current || !opener.isConnected) return;
    if (copied) setCopy({ kind: "copied" });
    else if (canFocusCopyRecovery(opener, previousFocus)) setCopy({ kind: "manual", value: command, opener });
    else setCopy({ kind: "failed" });
  }

  return (
    <div className="technical-details">
      <Button variant="ghost" aria-controls={detailsID} aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon name="chevron" />
        Technical details
      </Button>
      <div id={detailsID} className="build-dependency-help" hidden={!open}>
        {reason === undefined ? null : <p className="build-detail-note build-detail-technical">{reason}</p>}
        <p className="build-detail-note">
          Optional local download command for {projectPossessive} <code>{folder}</code> folder (this command is not read-only and can rewrite <code>go.mod</code> there):
        </p>
        <pre className="build-command" tabIndex={0}><code>{command}</code></pre>
        <div className="workspace-actions">
          <Button variant="secondary" onClick={(event) => void copyCommand(event.currentTarget)}>Copy command</Button>
          {copy?.kind === "copied" ? <span className="build-detail-note" role="status">Copied command.</span> : null}
          {copy?.kind === "failed" ? <span className="build-detail-note" role="status">Couldn’t copy command. Try again.</span> : null}
        </div>
        <p className="build-detail-note">
          Highbay’s download keeps only <code>PATH</code>, <code>HOME</code>, and Go module settings (not <code>HTTPS_PROXY</code> or your SSH agent) and runs against staged manifests, so a local download can succeed while Highbay’s fails. If it succeeds locally, check those Go settings, <code>.netrc</code>, or <code>go env -w</code> where Highbay runs.
        </p>
      </div>
      <CopyRecoveryDialog id={`${detailsID}-copy`} title="Copy command" label="Dependency download command"
        text={recovery?.value} opener={recovery?.opener} onClose={() => setCopy(undefined)} />
    </div>
  );
}
