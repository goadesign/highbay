// Renders the Build Acceptance tests detail panel, using TestPreparationRecovery
// when recovery is available and saved.test_writer.report (never preparation
// presence or English step prose) to distinguish never-run checks from
// "Last test check." and link update guidance for pre-v0.5.0 failures.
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
  Button, CopyRecoveryDialog, Icon, LinkButton, RoleAvatar, TechnicalDetails, WorkspaceWriteButton,
  canFocusCopyRecovery, useFocusOnRemoval, writeClipboardText,
} from "../../ui";

const highbayUpdateGuideURL =
  "https://github.com/goadesign/highbay/blob/main/docs/REFERENCE.md#project-state-across-updates";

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
// keyboard focus on its heading (or the surviving detail panel heading if this
// row unmounts on the same build) when Prepare tests again leaves the page.
export function BuildTestsDetail({
  projectName, statusMark, rowDescription, testerStatus, prepareTests, testerRecovery, testerRole,
  testerActivity, testerBlocker, hasWorkerReport = false, hasRecovery, paused, availability,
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
  hasWorkerReport?: boolean;
  hasRecovery: boolean;
  paused: boolean;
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
  const recoverTestsFocus = useFocusOnRemoval(testsHeading, "#build-stage-detail h2");
  const role = testerRole;
  // As for a Builder, a waiting Tester says why in its terminal row.
  const wait = testerStatus.ready ? undefined : workerWait(testerBlocker);
  const blockerText = testerBlocker !== undefined && !(hasRecovery && isStartableBlocker(testerBlocker))
    ? describeWorkerBlocker(testerBlocker, serviceTitles)
    : undefined;
  // In the no-recovery branch below, a report-0 could_not_run is a failure
  // saved before v0.5.0; pair its step with the compatibility section without
  // parsing step prose (testerRecovery suppresses the step when a notice holds
  // the row).
  const showUpdateGuidance = testerStatus.state === "could_not_run" && testerStatus.report === 0;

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
          {testerStatus.state === "could_not_run" && testerStatus.report > 0 ? <><strong>Last test check.</strong>{" "}</> : null}
          {testerStatus.detail}
        </p>
      )}
      {/* A notice in this row already holds the next step and its controls. */}
      {testerStatus.step === undefined || testerRecovery !== undefined ? null : (
        <p className="build-detail-note">
          {testerStatus.step}
          {showUpdateGuidance ? <>
            {" "}
            <a className="adoption-policies" href={highbayUpdateGuideURL}
              target="_blank" rel="noopener noreferrer">
              Update guidance
            </a>
          </> : null}
        </p>
      )}
      {testerStatus.note === undefined || hasWorkerReport || testerRecovery !== undefined ? null : (
        <p className="build-detail-note">{testerStatus.note}</p>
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
          <Button variant="secondary" availability={availability} onClick={() => onMessageTester(role)}>Message</Button>
        </div>
      )}
      {wait === undefined ? null : <p className="build-detail-note">{describeWorkerWait(wait, false, serviceTitles)}</p>}
    </> : workerControls}
  </>;
}

// TestPreparationSection presents a concise plain-English summary and recovery
// action above the fold, keeping raw server/OS errors, environment specifics,
// and optional local commands behind closed Technical details disclosures with
// zero project-reset or Set aside prompts.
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
  const projectScope = projectName === undefined || projectName === "" ? "this project" : projectName;
  const repairSummary = repair.kind === "dependency_download" ? <>
    <p className="build-detail-note">Highbay couldn’t download the Go dependencies for the acceptance tests.</p>
    <p className="build-detail-note">Check the network and Go settings on the machine running Highbay.</p>
  </> : repair.kind === "working_copy" ? (
    <p className="build-detail-note">
      Highbay couldn’t write the acceptance tests to the Tester’s working copy (<code>{repair.folder}</code> in {projectScope}). Check write permissions and free disk space.
    </p>
  ) : reason === undefined ? null : (
    <p className="build-detail-note build-detail-technical">{reason}</p>
  );
  const repairDetails = repair.kind === "dependency_download" ? (
    <TestDependencyDetails projectName={projectName} reason={reason} folder={repair.folder} command={repair.command} />
  ) : repair.kind === "working_copy" && reason !== undefined ? (
    <TechnicalDetails output={reason} />
  ) : null;

  switch (next.action) {
    case "prepare_again":
      return <>
        {repairSummary}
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
        {repairDetails}
      </>;
    case "resume_first":
      return <>
        {repairSummary}
        {hasNotice ? null : <p className="build-detail-note">Resume the build first.</p>}
        {repairDetails}
      </>;
    case "confirm_stopped":
      return <>
        {repairSummary}
        {hasNotice || step === undefined ? null : <p className="build-detail-note">{step}</p>}
      </>;
    default: {
      const exhaustive: never = next;
      return exhaustive;
    }
  }
}

// TestDependencyDetails keeps literal server failure output, Go environment
// specifics, and the optional local download command behind a closed accessible
// disclosure matching TechnicalDetails's presentation.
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
        {reason === undefined ? null : <pre className="adoption-output-pre" tabIndex={0}>{reason}</pre>}
        <p className="build-detail-note">
          Highbay downloads what the test module in the Tester’s working copy lists. Its download keeps only <code>PATH</code>, <code>HOME</code>, and Go module settings (such as <code>GOPROXY</code> and <code>GOPRIVATE</code>), not <code>HTTPS_PROXY</code> or your SSH agent. Check those settings, <code>~/.netrc</code>, saved Go configuration (via <code>go env</code>), and the Go version on the machine running Highbay.
        </p>
        <p className="build-detail-note">
          Run in {projectPossessive} <code>{folder}</code> folder to see the download error. This may update <code>go.mod</code>. A download that succeeds in your shell doesn’t prove Highbay’s server environment succeeds.
        </p>
        <pre className="build-command" tabIndex={0}><code>{command}</code></pre>
        <div className="workspace-actions">
          <Button variant="secondary" onClick={(event) => void copyCommand(event.currentTarget)}>Copy command</Button>
          {copy?.kind === "copied" ? <span className="build-detail-note" role="status">Copied command.</span> : null}
          {copy?.kind === "failed" ? <span className="build-detail-note" role="status">Couldn’t copy command. Try again.</span> : null}
        </div>
      </div>
      <CopyRecoveryDialog id={`${detailsID}-copy`} title="Copy command" label="Dependency download command"
        text={recovery?.value} opener={recovery?.opener} onClose={() => setCopy(undefined)} />
    </div>
  );
}
