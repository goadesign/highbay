// Baseline check execution, captured check-output reading, isolated baseline
// test repair, and migrate-first legacy cleanup orchestration for Discover.
import {
  baselineEvidenceForOperation, restartableCheck, stoppableCheck,
  type BaselineLogSelection, type BaselineOutputState, type CheckAction, type CheckDetails, type RepositoryCheck,
} from "./domain/adoption";
import { appendCheckOutput } from "./domain/check-log";
import type { CleanupStoryReportState } from "./domain/migration";
import type { CheckedFileSourceRead, RepairDiffState, RepairFileState, ReviewedFile } from "./domain/test-repair";
import type { Outcome } from "./transport";
import type {
  BaselineTestFailure, CheckedFileSource, GetLegacyCleanupFileSourceRequest, GetRepositoryFindingFileRequest,
  GetTestRepairFileRequest, LegacyCleanup, Operations, RepositoryFindingFile, TesterCheckRecovery, TestRepair, WorkspaceAdoption,
  WorkspaceOverview,
} from "./types";
import type { WorkspaceRequest } from "./workspace-route";

export interface AdoptionControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
  acceptDiscard: (attempt: TestRepair | LegacyCleanup) => void;
  // closeReference closes the Reference pane, which shares the side place
  // with check output and review files; only one of them is open at a time.
  closeReference: () => void;
  getCheckedReviews: () => { repair: TestRepair | undefined; cleanup: LegacyCleanup | undefined };
  // getAdoption reads the loaded workspace's repository setup, if any.
  getAdoption: () => WorkspaceAdoption | undefined;
  getTesterCheckRecovery: () => TesterCheckRecovery | undefined;
}

// workspaceAfterDiscard applies the saved response to the matching attempt.
// A response from an earlier attempt cannot replace the current one.
export function workspaceAfterDiscard(
  workspace: WorkspaceOverview | null, attempt: TestRepair | LegacyCleanup,
): WorkspaceOverview | null {
  if (workspace === null) return null;
  if ("repair_id" in attempt) {
    return workspace.test_repair?.repair_id === attempt.repair_id ? { ...workspace, test_repair: attempt } : workspace;
  }
  const migration = workspace.migration;
  if (migration?.cleanup?.cleanup_id !== attempt.cleanup_id) return workspace;
  return { ...workspace, migration: { ...migration, cleanup: attempt } };
}

type ActionState<Step> = { pending: Step | null; error: string | null };

// CheckConfirmation belongs to the operation the owner saw when confirming.
type CheckConfirmation = CheckAction<"confirm">;

// CheckChange is the owner's Stop or Restart, bound to the check it acts on.
type CheckChange = CheckAction<"stop" | "restart">;

function actionState<Step>(): ActionState<Step> {
  return { pending: null, error: null };
}

// WorkingCopySelection identifies the review and target that own the open pane.
export type WorkingCopySelection =
  Pick<Operations["list_build_working_copy_files"]["request"], "target_id" | "review_id"> & { lastCheckPath?: string };

// RepositoryFindingRead follows the selected path while the server checks
// that the current finding still identifies that file and version.
export type RepositoryFindingRead = { selected: GetRepositoryFindingFileRequest } & (
  | { status: "loading" }
  | { status: "ready"; file: RepositoryFindingFile }
  | { status: "stale" }
  | { status: "unavailable"; message: string }
);

// Evidence is the check output or selected file open beside the workspace.
export type Evidence =
  | { kind: "output"; output: BaselineOutputState; opener: HTMLButtonElement }
  | { kind: "repository_file"; read: RepositoryFindingRead }
  | { kind: "import_file"; opID: string; path: string }
  | { kind: "repair_file"; file: RepairFileState; source?: CheckedFileSourceRead }
  | { kind: "cleanup_source"; selected: GetLegacyCleanupFileSourceRequest; baseCommit: string; source: CheckedFileSourceRead }
  | { kind: "working_copy"; review: WorkingCopySelection }
  // check_guide is How to check for the unconfirmed check opID.
  | { kind: "check_guide"; opID: string };

// changedCheckStatus announces that the check the page showed was confirmed,
// stopped, restarted or replaced elsewhere first, or ended on its own, so
// Discover now shows another step.
const changedCheckStatus = "This check changed. Discover shows its current state.";

// checkedSourceRead keeps a stale selection distinct from a Git read failure.
function checkedSourceRead(result: Outcome<CheckedFileSource>): CheckedFileSourceRead {
  if (result.ok) return { status: "ready", file: result.result };
  if (result.status === 404 || result.status === 409) return { status: "stale" };
  return { status: "unavailable", message: result.message };
}

function newOutput(opID: string, title: string): BaselineOutputState {
  return {
    title,
    opID,
    loading: false,
    pages: [],
    nextCursor: undefined,
    selection: undefined,
    capturedBytes: 0,
    droppedBytes: 0,
    error: null,
  };
}

function emptyDiff(): RepairDiffState {
  return {
    open: false,
    kind: "repair",
    subjectID: null,
    candidateCommit: null,
    checkOpID: null,
    fileNames: null,
    files: [],
    source: null,
    loading: false,
    text: "",
    nextCursor: undefined,
    error: null,
    staleCandidate: false,
  };
}

// candidateDiffVersion identifies a complete patch for the requested attempt
// and the saved files of that same candidate, which its headings can open.
function candidateDiffVersion(
  kind: RepairDiffState["kind"], subjectID: string,
  repair: TestRepair | undefined, cleanup: LegacyCleanup | undefined,
): { commit: string; checkOpID: string; files: ReviewedFile[] } | undefined {
  if (kind === "repair" && repair?.repair_id === subjectID && repair.diff_available && repair.candidate !== undefined) {
    const { candidate, base_commit: baseCommit } = repair;
    return {
      commit: candidate.commit, checkOpID: candidate.candidate_check.op_id,
      files: candidate.changed_files.map((file) => {
        const deleted = file.change === "deleted";
        return { path: file.path, deleted, commit: deleted ? baseCommit : candidate.commit };
      }),
    };
  }
  if (kind === "cleanup" && cleanup?.cleanup_id === subjectID && cleanup.diff_available && cleanup.candidate !== undefined) {
    return {
      commit: cleanup.candidate.commit, checkOpID: cleanup.candidate.module_check.op_id,
      files: cleanup.candidate.retired_files.map((path) => ({ path, deleted: true, commit: cleanup.base_commit })),
    };
  }
  return undefined;
}

function emptyStoryReport(): CleanupStoryReportState {
  return {
    open: false,
    runID: null,
    loading: false,
    run: null,
    error: null,
  };
}

export function createAdoptionController(host: AdoptionControllerHost) {
  let confirmation: CheckConfirmation | undefined;
  let diffSeq = 0;
  // evidenceSeq orders every evidence change and read; a reply started
  // before a newer change is dropped.
  let evidenceSeq = 0;
  let outputRead: AbortController | undefined;
  let reportSeq = 0;
  let sourceRead: AbortController | undefined;
  // restartFocus names the check the owner stopped from this page, whose
  // Restart takes the focus once when it appears; see takeRestartFocus.
  let restartFocus: string | undefined;
  // checkChange is the owner's latest Stop or Restart, bound to its check;
  // see checkChangeFor.
  let checkChange: CheckChange | undefined;
  const state = {
    baseline: actionState<"start">(),
    repair: actionState<"start" | "approve" | "discard">(),
    confirmedRepairKey: null as string | null,
    cleanup: actionState<"start" | "skip" | "approve" | "discard">(),
    confirmedCleanupKey: null as string | null,
    findingRecheck: 0,
    evidence: null as Evidence | null,
    diff: emptyDiff(),
    storyReport: emptyStoryReport(),
  };

  function resetSession() {
    diffSeq += 1;
    reportSeq += 1;
    clearEvidence();
    state.baseline = actionState();
    confirmation = undefined;
    checkChange = undefined;
    restartFocus = undefined;
    state.repair = actionState();
    state.confirmedRepairKey = null;
    state.cleanup = actionState();
    state.confirmedCleanupKey = null;
    state.findingRecheck = 0;
    state.diff = emptyDiff();
    state.storyReport = emptyStoryReport();
  }

  // showEvidence opens next in the side place, replacing what was open there
  // and the Reference pane, and drops replies started for the replaced item.
  function showEvidence(next: Evidence) {
    clearEvidence();
    state.evidence = next;
    host.closeReference();
    host.render();
  }

  // clearEvidence cancels a source read in the discarded pane.
  function clearEvidence() {
    stopReadingOutput();
    evidenceSeq += 1;
    sourceRead?.abort();
    sourceRead = undefined;
    state.evidence = null;
  }

  function closeEvidence() {
    clearEvidence();
    host.render();
  }

  function shownOutput(): BaselineOutputState | undefined {
    return state.evidence?.kind === "output" ? state.evidence.output : undefined;
  }

  // isOutputOpen and openImportPath answer what the side place shows for one check.
  function isOutputOpen(opID: string): boolean {
    return shownOutput()?.opID === opID;
  }

  function openImportPath(opID: string): string | undefined {
    const evidence = state.evidence;
    return evidence?.kind === "import_file" && evidence.opID === opID ? evidence.path : undefined;
  }

  function closeRepairDiff() {
    diffSeq += 1;
    state.diff = emptyDiff();
    host.render();
  }

  function closeCleanupStoryReport() {
    reportSeq += 1;
    state.storyReport = emptyStoryReport();
    host.render();
  }

  // A write may have succeeded even when its reply was lost. Read the saved
  // workspace before allowing another action, without repeating the write.
  // Replacing action state on sign-in makes old requests stop at either await.
  async function runAction<Result, Group extends "baseline" | "repair" | "cleanup">(
    group: Group,
    step: NonNullable<(typeof state)[Group]["pending"]>,
    request: () => Promise<Outcome<Result>>,
    accept: (result: Result) => string,
  ) {
    const action: ActionState<typeof step> = state[group];
    if (action.pending !== null || !host.canAct()) return;
    action.pending = step;
    action.error = null;
    host.render();
    const result = await request();
    if (state[group] !== action) return;
    if (result.ok) host.announceStatus(accept(result.result));
    await host.refresh();
    if (state[group] !== action) return;
    action.pending = null;
    if (!result.ok) action.error = result.message;
    host.render();
  }

  function runBaseline(commit: string) {
    return runAction("baseline", "start", () => host.request("run_baseline_check", { commit }),
      () => "Baseline check started.");
  }

  // Rerun the check the owner saw, using the same in-flight guard and refresh as the first run.
  function rerunBaseline(opID: string) {
    return runAction("baseline", "start", () => host.request("rerun_baseline_check", { op_id: opID }),
      () => "Baseline check started.");
  }

  // confirmationFor gives the notice only the action for its own check.
  function confirmationFor(opID: string): CheckConfirmation | undefined {
    return confirmation?.opID === opID ? confirmation : undefined;
  }

  // confirmationSubject keeps independent check holds tied to their own responses.
  function confirmationSubject(opID: string): "tester" | "repository" | undefined {
    if (host.getAdoption()?.unconfirmed_check?.op_id === opID) return "repository";
    if (host.getTesterCheckRecovery?.()?.op_id === opID) return "tester";
    return undefined;
  }

  // Confirm the operation shown by the current workspace.
  async function confirmCheckStopped(opID: string) {
    const subject = confirmationSubject(opID);
    if (!host.canAct() || subject === undefined ||
        confirmationFor(opID)?.pending === "confirm") return;
    // The guide's subject ends with this confirmation, so it closes first.
    if (isCheckGuideOpen(opID)) clearEvidence();
    const action: CheckConfirmation = { opID, pending: "confirm", error: null };
    confirmation = action;
    host.render();
    const result = await host.request("confirm_check_stopped", { op_id: opID });
    if (confirmation !== action) return;
    // The workspace follow may already have read the change. Otherwise read
    // the saved state before interpreting the reply, even after a refusal.
    if (confirmationSubject(opID) === subject) await host.refresh();
    if (confirmation !== action) return;
    const current = subject === "tester" ? host.getTesterCheckRecovery?.()?.op_id : host.getAdoption()?.unconfirmed_check?.op_id;
    confirmation = undefined;
    if (current === opID && !result.ok) confirmation = { opID, pending: null, error: result.message };
    else if (result.ok && (current === undefined || current === opID)) {
      host.announceStatus(subject === "tester" ? "Commands confirmed stopped. The Tester can submit a fresh report."
        : "Highbay removed the check’s temporary files.");
    } else host.announceStatus(!result.ok && result.status === 503 ? result.message : changedCheckStatus);
    host.render();
  }

  // checkChangeFor gives a check only the Stop or Restart of its own
  // operation, so another check's request in flight or refusal never disables
  // or labels it.
  function checkChangeFor(opID: string): CheckChange | undefined {
    return checkChange?.opID === opID ? checkChange : undefined;
  }

  // Stop the running check, or restart the stopped one, that the owner sees.
  // A refusal shows beside the check only while the refreshed workspace still
  // offers the same action on that check. Otherwise another tab, or the check
  // itself, changed it first, and the page announces that Discover shows its
  // current state. A change to another check while this one is on its way
  // replaces it, and this reply then changes nothing on the page.
  async function changeCheck(step: "stop" | "restart", check: RepositoryCheck) {
    if ((checkChangeFor(check.opID)?.pending ?? null) !== null || !host.canAct()) return;
    const action: CheckChange = { opID: check.opID, pending: step, error: null };
    checkChange = action;
    if (step === "stop") restartFocus = check.opID;
    host.render();
    const payload = { op_id: check.opID };
    const result = step === "stop"
      ? await host.request("stop_repository_check", payload)
      : await host.request("retry_repository_check", payload);
    if (checkChange !== action) return;
    await host.refresh();
    if (checkChange !== action) return;
    checkChange = undefined;
    const adoption = host.getAdoption();
    const offered = step === "stop" ? stoppableCheck(adoption) : restartableCheck(adoption);
    const subject = check.check === "dependencies" ? "dependency check" : "tests";
    if (step === "stop" && !result.ok && restartFocus === check.opID) restartFocus = undefined;
    if (result.ok) host.announceStatus(step === "stop" ? `Stopping the ${subject}.` : `Restarted the ${subject}.`);
    else if (offered?.opID === check.opID) checkChange = { ...action, pending: null, error: result.message };
    else host.announceStatus(changedCheckStatus);
    host.render();
  }

  // takeRestartFocus reports, once, whether the Restart of the check with
  // opID is the one this page's accepted Stop left without focus. Discover can
  // place the stopped check's panel elsewhere than the running one, so the
  // controller, not the panel, remembers the stop.
  function takeRestartFocus(opID: string): boolean {
    if (restartFocus !== opID) return false;
    restartFocus = undefined;
    return true;
  }

  // How to check opens in the side place it shares with check output and
  // Reference. It stays open only while the workspace still shows its check.
  function openCheckGuide(opID: string) {
    showEvidence({ kind: "check_guide", opID });
  }

  function isCheckGuideOpen(opID: string): boolean {
    return state.evidence?.kind === "check_guide" && state.evidence.opID === opID;
  }

  // Admit the view and its requested output together. Only the admitted
  // view can receive pages, including when the same check is opened again.
  function readOutput(selection: BaselineLogSelection | undefined, append = false): boolean {
    const evidence = state.evidence;
    if (!host.canAct() || evidence?.kind !== "output") return false;
    const current = evidence.output;
    stopReadingOutput();
    const controller = new AbortController();
    outputRead = controller;
    const cursor = append ? current.nextCursor : selection?.kind === "test" ? selection.cursor : undefined;
    const output = evidence.output = {
      ...current,
      loading: true,
      error: null,
      pages: append ? current.pages : [],
      nextCursor: cursor,
      selection,
      capturedBytes: append ? current.capturedBytes : 0,
      droppedBytes: append ? current.droppedBytes : 0,
    };
    host.render();
    void readOutputPages(output, cursor, controller);
    return true;
  }

  // Whole-log reads follow all retained cursors. Named tests read one
  // portion at a time and let the person decide when to read further.
  async function readOutputPages(output: BaselineOutputState, cursor: string | undefined, controller: AbortController) {
    const wholeLog = output.selection?.kind !== "test";
    do {
      const result = await host.request("read_check_output",
        cursor === undefined ? { op_id: output.opID } : { cursor }, controller.signal);
      if (controller.signal.aborted || shownOutput() !== output) return;
      if (!result.ok) {
        output.loading = false;
        output.error = { status: result.status, message: result.message };
        host.render();
        break;
      }
      cursor = result.result.next_cursor;
      output.pages = appendCheckOutput(output.pages, result.result.text);
      output.nextCursor = cursor;
      output.capturedBytes = result.result.captured_bytes;
      output.droppedBytes = result.result.dropped_bytes;
      output.loading = cursor !== undefined && wholeLog;
      host.render();
    } while (cursor !== undefined && wholeLog);
    if (outputRead === controller) outputRead = undefined;
  }

  // stopReadingOutput cancels a pending page when the person leaves the log.
  function stopReadingOutput() {
    outputRead?.abort();
    outputRead = undefined;
  }

  function openOutput(opID: string, title: string, opener: HTMLButtonElement, details?: CheckDetails) {
    if (!host.canAct()) return;
    showEvidence({ kind: "output", output: { ...newOutput(opID, title), details }, opener });
    if (details === undefined) readOutput(undefined);
  }

  async function loadBaselineFailures() {
    const output = shownOutput();
    const failures = output?.failures;
    if (!host.canAct() || output === undefined || failures === undefined || failures.loading) return;
    const { opID } = output;
    const cursor = failures.page?.next_cursor;
    failures.loading = true;
    failures.error = null;
    host.render();
    const result = await host.request("get_baseline_test_failures", {
      op_id: opID,
      cursor,
      log_details: output.details === undefined ? undefined : true,
    });
    if (shownOutput()?.failures !== failures) return;
    failures.loading = false;
    if (result.ok) {
      failures.page = {
        ...result.result,
        failures: [...(failures.page?.failures ?? []), ...result.result.failures],
      };
    } else {
      failures.error = result.message;
    }
    host.render();
    if (result.ok && output.details === undefined && shownOutput()?.selection === undefined &&
      failures.page?.failures.length === 0) {
      readOutput(undefined);
    }
  }

  // Open the saved check and load its failure index independently of the log.
  function openBaselineOutput(opID: string, title: string, opener: HTMLButtonElement, details?: CheckDetails) {
    if (!host.canAct()) return;
    const output = {
      ...newOutput(opID, title),
      details,
      failures: { page: null, loading: false, error: null },
    };
    showEvidence({ kind: "output", output, opener });
    void loadBaselineFailures();
  }

  function readOutputFromFailure(failure: Pick<BaselineTestFailure, "test" | "package">, cursor: string) {
    return readOutput({ kind: "test", test: failure.test, package: failure.package, cursor });
  }

  function readFullOutput() {
    return readOutput({ kind: "full" });
  }

  function returnToBaselineFailures() {
    const evidence = state.evidence;
    if (evidence?.kind !== "output") return;
    const { opID, title, failures, details } = evidence.output;
    stopReadingOutput();
    evidence.output = { ...newOutput(opID, title), failures, details };
    host.render();
  }

  function openImportFile(opID: string, path: string) {
    showEvidence({ kind: "import_file", opID, path });
  }

  // openWorkingCopyFiles shows the current files for one unresolved review.
  function openWorkingCopyFiles(review: WorkingCopySelection) {
    if (host.canAct()) showEvidence({ kind: "working_copy", review });
  }

  // openRepositoryFindingFile shows the file only from the version the server
  // can still authorize. A newer selection discards the old reply.
  async function openRepositoryFindingFile(selected: GetRepositoryFindingFileRequest) {
    if (!host.canAct()) return;
    showEvidence({ kind: "repository_file", read: { selected, status: "loading" } });
    const seq = evidenceSeq;
    const controller = new AbortController();
    sourceRead = controller;
    const result = await host.request("get_repository_finding_file", selected, controller.signal);
    if (controller.signal.aborted || seq !== evidenceSeq) return;
    sourceRead = undefined;
    state.evidence = { kind: "repository_file", read: result.ok
      ? { selected, status: "ready", file: result.result }
      : result.status === 409 || result.status === 404
        ? { selected, status: "stale" }
        : { selected, status: "unavailable", message: result.message } };
    host.render();
  }

  // reconcileRepositoryFindings clears the file when a newer scan replaces
  // its finding. The workspace renders after accepting that scan.
  function reconcileRepositoryFindings(adoption: WorkspaceAdoption | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "repository_file") return;
    const { selection } = evidence.read.selected;
    if (adoption?.repository.findings.some(({ files }) =>
      files.type === "listed" && files.value.selection === selection)) return;
    clearEvidence();
  }

  // recheckRepositoryFindings drops reads and pages from the prior check,
  // including a local file whose path still appears after rescanning.
  function recheckRepositoryFindings(): Promise<boolean> {
    state.findingRecheck += 1;
    if (state.evidence?.kind === "repository_file") closeEvidence();
    else host.render();
    return host.refresh();
  }

  // openRepairFile requests the selected file against the exact checked commit.
  // A newer selection or workspace refresh can invalidate the request before it returns.
  async function openRepairFile(selected: GetTestRepairFileRequest) {
    if (!host.canAct()) return;
    showEvidence({ kind: "repair_file", file: { selected, status: "loading" } });
    const seq = evidenceSeq;
    const result = await host.request("get_test_repair_file", selected);
    if (seq !== evidenceSeq) return;
    const file: RepairFileState = result.ok
      ? { selected, status: "ready", comparison: result.result }
      : result.status === 404 || result.status === 409
        ? { selected, status: "stale" }
        : { selected, status: "unavailable", message: result.message };
    state.evidence = { kind: "repair_file", file };
    host.render();
  }

  // openRepairSource fetches the whole version only when the owner asks for it.
  async function openRepairSource() {
    const evidence = state.evidence;
    if (!host.canAct() || evidence?.kind !== "repair_file" || evidence.file.status !== "ready") return;
    const seq = ++evidenceSeq;
    state.evidence = { ...evidence, source: { status: "loading" } };
    host.render();
    const result = await host.request("get_test_repair_file_source", evidence.file.selected);
    if (seq !== evidenceSeq) return;
    state.evidence = { ...evidence, source: checkedSourceRead(result) };
    host.render();
  }

  // showRepairComparison discards the full-file read and restores the open hunks.
  function showRepairComparison() {
    const evidence = state.evidence;
    if (evidence?.kind !== "repair_file") return;
    evidenceSeq += 1;
    state.evidence = { kind: "repair_file", file: evidence.file };
    host.render();
  }

  // openCleanupSource opens a listed deletion as it appeared at the migration commit.
  async function openCleanupSource(selected: GetLegacyCleanupFileSourceRequest, baseCommit: string) {
    if (!host.canAct()) return;
    showEvidence({ kind: "cleanup_source", selected, baseCommit, source: { status: "loading" } });
    const seq = evidenceSeq;
    const result = await host.request("get_legacy_cleanup_file_source", selected);
    if (seq !== evidenceSeq) return;
    state.evidence = { kind: "cleanup_source", selected, baseCommit, source: checkedSourceRead(result) };
    host.render();
  }

  // reconcileRepairReview clears a file's bytes when the saved review no longer owns them.
  // The workspace renders after accepting the refreshed repair.
  function reconcileRepairReview(repair: TestRepair | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "repair_file" || evidence.file.status === "stale") return;
    const { selected } = evidence.file;
    if (repair?.repair_id === selected.repair_id &&
        repair.state !== "merged" && repair.state !== "discarding" && repair.state !== "discarded" &&
        repair.candidate?.commit === selected.candidate_commit &&
        repair.candidate.changed_files.some((file) => file.path === selected.path)) return;
    evidenceSeq += 1;
    state.evidence = { kind: "repair_file", file: { selected, status: "stale" },
      source: evidence.source === undefined ? undefined : { status: "stale" } };
  }

  // reconcileCleanupReview clears the retired source on a candidate replacement or discard.
  function reconcileCleanupReview(cleanup: LegacyCleanup | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "cleanup_source" || evidence.source.status === "stale") return;
    const { selected } = evidence;
    if (cleanup?.cleanup_id === selected.cleanup_id && cleanup.base_commit === evidence.baseCommit &&
        cleanup.state !== "discarding" && cleanup.state !== "discarded" &&
        cleanup.candidate?.commit === selected.candidate_commit &&
        cleanup.candidate.retired_files.includes(selected.path)) return;
    evidenceSeq += 1;
    state.evidence = { ...evidence, source: { status: "stale" } };
  }

  // reopenCheckedReview refreshes the workspace and closes the stale file if still open.
  async function reopenCheckedReview() {
    const seq = evidenceSeq;
    if (await host.refresh() && seq === evidenceSeq) closeEvidence();
  }

  // reconcileWorkspace clears the refusal and side pane when the latest
  // workspace no longer owns them. The caller renders after accepting it.
  function reconcileWorkspace(
    adoption: WorkspaceAdoption | undefined,
    repair: TestRepair | undefined,
    cleanup: LegacyCleanup | undefined,
    testerCheck?: TesterCheckRecovery,
  ) {
    const pendingChecks = [adoption?.unconfirmed_check?.op_id, testerCheck?.op_id];
    if (confirmation?.pending === null && !pendingChecks.includes(confirmation.opID)) confirmation = undefined;
    // A refusal belongs to its check while the workspace offers that check
    // the same Stop or Restart; a later offer is a new chance.
    if (checkChange?.pending === null &&
      ![stoppableCheck(adoption)?.opID, restartableCheck(adoption)?.opID].includes(checkChange.opID)) checkChange = undefined;
    const output = shownOutput();
    if (output?.failures !== undefined && baselineEvidenceForOperation(output.opID, adoption, repair) === undefined) {
      clearEvidence();
    }
    const guide = state.evidence;
    if (guide?.kind === "check_guide" && !pendingChecks.includes(guide.opID)) {
      clearEvidence();
      host.announceStatus(changedCheckStatus);
    }
    reconcileRepositoryFindings(adoption);
    reconcileRepairReview(repair);
    reconcileCleanupReview(cleanup);
    const diff = state.diff;
    if (diff.subjectID !== null && !diff.staleCandidate) {
      const current = candidateDiffVersion(diff.kind, diff.subjectID, repair, cleanup);
      if (current?.commit !== diff.candidateCommit || current?.checkOpID !== diff.checkOpID) clearStaleDiff();
    }
  }

  // followAddress closes the side place when the workspace moves to another
  // address: what it shows belongs to the page it was opened on.
  function followAddress(from: string, to: string) {
    if (from !== to) clearEvidence();
  }

  // Read source for a recorded test without moving the saved output cursor.
  async function viewBaselineSource(failure: Pick<BaselineTestFailure, "package" | "test">) {
    const output = shownOutput();
    if (!host.canAct() || output === undefined) return;
    const { opID } = output;
    const seq = evidenceSeq;
    sourceRead?.abort();
    const controller = new AbortController();
    sourceRead = controller;
    const selected = { package: failure.package, test: failure.test };
    output.source = { ...selected, state: "loading" };
    host.render();
    const read = await host.request("get_baseline_test_source", { op_id: opID, ...selected }, controller.signal);
    if (controller.signal.aborted || seq !== evidenceSeq) return;
    const shown = shownOutput();
    if (shown?.opID !== opID) return;
    sourceRead = undefined;
    shown.source = read.ok
      ? { ...selected, state: "ready", result: read.result }
      : { ...selected, state: "unavailable", message: read.message };
    host.render();
  }

  function returnToBaselineOutput() {
    const output = shownOutput();
    if (output?.source === undefined) return;
    sourceRead?.abort();
    sourceRead = undefined;
    delete output.source;
    host.render();
  }

  function loadMoreOutput() {
    const output = shownOutput();
    if (output === undefined || output.loading || output.nextCursor === undefined && output.error === null) return;
    readOutput(output.selection, true);
  }

  function startTestRepair(commit: string) {
    return runAction("repair", "start", () => host.request("start_test_repair", { commit }),
      (repair) => repair.reason.type === "failed_baseline" ? "Baseline test repair started." : "Preparing an update.");
  }

  function approveTestRepair(repairID: string, candidateCommit: string) {
    return runAction("repair", "approve", () => host.request("approve_test_repair", {
      repair_id: repairID, candidate_commit: candidateCommit,
    }), (repair) => {
      clearCandidateReview("repair", repairID);
      return repair.reason.type === "failed_baseline" ? "Baseline test repair merged." : "Update applied.";
    });
  }

  function discardTestRepair(repairID: string) {
    return runAction("repair", "discard", () => host.request("discard_test_repair", { repair_id: repairID }), (repair) => {
      clearCandidateReview("repair", repairID);
      host.acceptDiscard(repair);
      const status = repair.reason.type === "failed_baseline" ? "Baseline test repair discarded." : "Update discarded.";
      return repair.message === undefined ? status : `${status} ${repair.message}`;
    });
  }

  function setRepairConfirmed(key: string, checked: boolean) {
    state.confirmedRepairKey = checked ? key : null;
    host.render();
  }

  function startLegacyCleanup(featureChangeID: string) {
    return runAction("cleanup", "start", () => host.request("start_legacy_cleanup", { feature_change_id: featureChangeID }),
      () => "Legacy cleanup started.");
  }

  function skipLegacyCleanup(featureChangeID: string) {
    return runAction("cleanup", "skip", () => host.request("skip_legacy_cleanup", { feature_change_id: featureChangeID }),
      () => "Kept legacy code. Your saved feature is ready to start.");
  }

  function approveLegacyCleanup(cleanupID: string, candidateCommit: string) {
    return runAction("cleanup", "approve", () => host.request("approve_legacy_cleanup", {
      cleanup_id: cleanupID, candidate_commit: candidateCommit,
    }), () => {
      clearCandidateReview("cleanup", cleanupID);
      return "Legacy cleanup applied.";
    });
  }

  function discardLegacyCleanup(cleanupID: string) {
    return runAction("cleanup", "discard", () => host.request("discard_legacy_cleanup", { cleanup_id: cleanupID }), (cleanup) => {
      clearCandidateReview("cleanup", cleanupID);
      host.acceptDiscard(cleanup);
      const status = "Legacy cleanup discarded.";
      return cleanup.message === undefined ? status : `${status} ${cleanup.message}`;
    });
  }

  function clearCandidateReview(kind: "repair" | "cleanup", subjectID: string) {
    if (kind === "repair") state.confirmedRepairKey = null;
    else state.confirmedCleanupKey = null;
    if (state.diff.kind === kind && state.diff.subjectID === subjectID) {
      diffSeq += 1;
      state.diff = emptyDiff();
    }
  }

  function setCleanupConfirmed(key: string, checked: boolean) {
    state.confirmedCleanupKey = checked ? key : null;
    host.render();
  }

  async function openCleanupStoryReport(runID: string) {
    if (!host.canAct()) return;
    const seq = ++reportSeq;
    state.storyReport = { open: true, runID, loading: true, run: null, error: null };
    host.render();
    const result = await host.request("get_verification", { run_id: runID });
    if (seq !== reportSeq || state.storyReport.runID !== runID || !state.storyReport.open) return;
    if (!result.ok) {
      state.storyReport = { open: true, runID, loading: false, run: null, error: result.message };
      host.render();
      return;
    }
    state.storyReport = { open: true, runID, loading: false, run: result.result, error: null };
    host.render();
  }

  // clearStaleDiff removes every page and prevents an earlier read from
  // restoring it. Keep the dialog open so the owner has a way to recover.
  function clearStaleDiff() {
    diffSeq += 1;
    state.diff = {
      ...state.diff, loading: false, text: "", nextCursor: undefined, error: null, staleCandidate: true, source: null,
    };
  }

  function canOpenCandidateDiff(kind: RepairDiffState["kind"], subjectID: string, commit?: string) {
    const { repair, cleanup } = host.getCheckedReviews();
    const current = candidateDiffVersion(kind, subjectID, repair, cleanup);
    return current !== undefined && (commit === undefined || current.commit === commit);
  }

  async function readCandidateDiffPage(
    kind: "repair" | "cleanup",
    subjectID: string,
    cursor: string | undefined,
    append: boolean,
  ) {
    if (!host.canAct()) return;
    const { repair, cleanup } = host.getCheckedReviews();
    const current = candidateDiffVersion(kind, subjectID, repair, cleanup);
    if (current === undefined || append && (current.commit !== state.diff.candidateCommit ||
        current.checkOpID !== state.diff.checkOpID)) return;
    const seq = ++diffSeq;
    state.diff = {
      ...state.diff,
      open: true,
      kind,
      subjectID,
      candidateCommit: current.commit,
      checkOpID: current.checkOpID,
      fileNames: append ? state.diff.fileNames : null,
      files: current.files,
      source: null,
      loading: true,
      error: null,
      staleCandidate: false,
      text: append ? state.diff.text : "",
      nextCursor: append ? state.diff.nextCursor : undefined,
    };
    host.render();
    const result = kind === "cleanup"
      ? await host.request(
        "get_legacy_cleanup_diff",
        cursor === undefined ? { cleanup_id: subjectID } : { cleanup_id: subjectID, cursor },
      )
      : await host.request(
        "get_test_repair_diff",
        cursor === undefined ? { repair_id: subjectID } : { repair_id: subjectID, cursor },
      );
    if (seq !== diffSeq || state.diff.kind !== kind || state.diff.subjectID !== subjectID || !state.diff.open) return;
    if (!result.ok) {
      if (result.status === 404 || result.status === 409 || result.status === 503 || (append && result.status === 422)) {
        clearStaleDiff();
        void host.refresh();
      } else {
        state.diff = { ...state.diff, loading: false, error: result.message };
      }
      host.render();
      return;
    }
    if (current.commit !== result.result.candidate_commit || current.checkOpID !== result.result.check_op_id) {
      clearStaleDiff();
      host.render();
      void host.refresh();
      return;
    }
    state.diff = {
      ...state.diff,
      fileNames: { moduleDirectory: result.result.module_directory, headings: result.result.file_headings },
      loading: false,
      text: append ? state.diff.text + result.result.text : result.result.text,
      nextCursor: result.result.next_cursor,
    };
    host.render();
  }

  // openDiffFile reads one of the patch's files at the patch's own commit and
  // shows it in place of the patch. The reply lands only while the sheet still
  // shows the read this call opened: Back, a newer selection, and a replacing
  // check, even of the same commit, each replace or clear the open file, so
  // their earlier reply is dropped. A refusal because the candidate moved
  // makes the whole sheet stale.
  async function openDiffFile(path: string) {
    const diff = state.diff;
    const file = diff.files.find((candidate) => candidate.path === path);
    const { kind, subjectID, candidateCommit } = diff;
    if (!host.canAct() || !diff.open || diff.staleCandidate || file === undefined ||
        subjectID === null || candidateCommit === null) return;
    const opened: NonNullable<RepairDiffState["source"]> = { file, read: { status: "loading" } };
    state.diff = { ...diff, source: opened };
    host.render();
    const result = kind === "cleanup"
      ? await host.request("get_legacy_cleanup_file_source",
        { cleanup_id: subjectID, candidate_commit: candidateCommit, path })
      : await host.request("get_test_repair_file_source",
        { repair_id: subjectID, candidate_commit: candidateCommit, path });
    if (state.diff.source !== opened) return;
    if (!result.ok && (result.status === 404 || result.status === 409)) {
      clearStaleDiff();
      host.render();
      void host.refresh();
      return;
    }
    state.diff = { ...state.diff, source: { file, read: checkedSourceRead(result) } };
    host.render();
  }

  // closeDiffFile returns the sheet to the patch; a read still in flight
  // finds no open file and is dropped.
  function closeDiffFile() {
    state.diff = { ...state.diff, source: null };
    host.render();
  }

  function openRepairDiff(repairID: string) {
    void readCandidateDiffPage("repair", repairID, undefined, false);
  }

  function openCleanupDiff(cleanupID: string) {
    void readCandidateDiffPage("cleanup", cleanupID, undefined, false);
  }

  function loadMoreRepairDiff() {
    if (state.diff.loading || state.diff.subjectID === null || state.diff.nextCursor === undefined) return;
    void readCandidateDiffPage(state.diff.kind, state.diff.subjectID, state.diff.nextCursor, true);
  }

  function reloadRepairDiff() {
    if (state.diff.subjectID === null) return;
    void readCandidateDiffPage(state.diff.kind, state.diff.subjectID, undefined, false);
  }

  return {
    state,
    // Opening a result replaces the pane's local focus even for the same check.
    get evidenceVersion() { return evidenceSeq; },
    resetSession,
    closeEvidence,
    isOutputOpen,
    openImportFile,
    openImportPath,
    openRepositoryFindingFile,
    reconcileWorkspace,
    recheckRepositoryFindings,
    openRepairFile,
    openWorkingCopyFiles,
    reopenCheckedReview,
    openRepairSource,
    showRepairComparison,
    openCleanupSource,
    followAddress,
    runBaseline,
    rerunBaseline,
    confirmationFor,
    confirmCheckStopped,
    stopCheck: (check: RepositoryCheck) => changeCheck("stop", check),
    restartCheck: (check: RepositoryCheck) => changeCheck("restart", check),
    takeRestartFocus,
    checkChangeFor,
    openCheckGuide,
    isCheckGuideOpen,
    openOutput,
    openBaselineOutput,
    returnToBaselineFailures,
    loadBaselineFailures,
    readOutputFromFailure,
    readFullOutput,
    viewBaselineSource,
    returnToBaselineOutput,
    loadMoreOutput,
    startTestRepair,
    approveTestRepair,
    discardTestRepair,
    setRepairConfirmed,
    startLegacyCleanup,
    skipLegacyCleanup,
    approveLegacyCleanup,
    discardLegacyCleanup,
    setCleanupConfirmed,
    openCleanupStoryReport,
    closeCleanupStoryReport,
    openRepairDiff,
    openDiffFile,
    closeDiffFile,
    openCleanupDiff,
    canOpenCandidateDiff,
    loadMoreRepairDiff,
    reloadRepairDiff,
    closeRepairDiff,
  };
}

export type AdoptionController = ReturnType<typeof createAdoptionController>;
