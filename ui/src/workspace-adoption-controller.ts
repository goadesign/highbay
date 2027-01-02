// Baseline check execution, captured check-output reading, isolated baseline
// test repair, and migrate-first legacy cleanup orchestration for Discover.
import {
  baselineEvidenceForOperation, continueError, currentServiceImports, type BaselineFailureList, type BaselineLogSelection,
  type BaselineOutputState, type CheckDetails, type FocusTargetRef,
} from "./domain/adoption";
import type { AffectedFilesSelection } from "./features/project/affected-files-pane";
import { appendCheckOutput } from "./domain/check-log";
import type { CleanupStoryReportState } from "./domain/migration";
import {
  checkedSourceRead, reviewReadFailure, type CheckedFileSourceRead, type RepairDiffState, type RepairFileState,
} from "./domain/test-repair";
import type { ServiceFilesSource } from "./features/build/build-model";
import type { WorkspaceAddress } from "./domain/journey";
import { replyUnconfirmed, type Failure, type Outcome } from "./transport";
import type {
  BaselineTestFailure, GetLegacyCleanupFileSourceRequest,
  GetTestRepairFileRequest, LegacyCleanup, Operations, TesterCheckRecovery, TestRepair, WorkspaceAdoption,
  WorkspaceOpenBuild, WorkspaceOverview,
} from "./types";
import { changedCheckStatus, createCheckActions, type CheckActionsHost, type CheckSubject } from "./workspace-check-actions";
import { createDiscardedRepairActions } from "./workspace-discarded-repair-actions";
import { createReviewDiffController } from "./workspace-review-diff-controller";

export interface AdoptionControllerHost extends CheckActionsHost {
  // rereadAfterAction reads the workspace again after an action's reply, to
  // settle that action. It answers true when the page shows that read,
  // "outdated" when the server answered but its parts changed between them
  // (the page reads them again), and false when the read failed or the
  // session ended.
  rereadAfterAction: () => Promise<boolean | "outdated">;
  acceptDiscard: (attempt: TestRepair | LegacyCleanup) => void;
  acceptDiscardRemoval: (retentionID: string) => void;
  repositoryWork: { workspace: () => WorkspaceOverview | null; navigate: (target: WorkspaceAddress) => void };
  // closeReference closes the Reference pane, which shares the side place
  // with check output and review files; only one of them is open at a time.
  closeReference: () => void;
  getCheckedReviews: () => { repair: TestRepair | undefined; cleanup: LegacyCleanup | undefined };
  // visit names the page the person has open; it changes whenever they open
  // another page. An action announces its success only on the visit that
  // pressed it.
  visit: () => number;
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

// ActionState is one Discover action group's step waiting for its reply, or
// the error its last failed reply left.
type ActionState<Step> = { pending: Step | null; error: string | null; warning?: string };

function actionState<Step>(): ActionState<Step> {
  return { pending: null, error: null };
}

// ServiceFilesSelection binds the open file pane to one service and source.
export type ServiceFilesSelection =
  Pick<Operations["list_build_working_copy_files"]["request"], "target_id" | "service_key"> & { source: ServiceFilesSource };

// ReviewFilesSelection keeps a file finder attached to one saved repair or cleanup check.
export interface ReviewFilesSelection {
  kind: RepairDiffState["kind"];
  id: string;
  commit: string;
  checkOpID: string;
  opener?: HTMLElement;
}

// Evidence is the check output or selected file open beside the workspace.
export type Evidence =
  | { kind: "output"; output: BaselineOutputState; opener: HTMLButtonElement; fallbackFocus?: FocusTargetRef }
  | { kind: "affected_files"; selection: AffectedFilesSelection }
  | { kind: "review_files"; finder: ReviewFilesSelection }
  | { kind: "repair_file"; file: RepairFileState; source?: CheckedFileSourceRead; finder?: ReviewFilesSelection }
  | { kind: "cleanup_source"; selected: GetLegacyCleanupFileSourceRequest; baseCommit: string;
      source: CheckedFileSourceRead; finder?: ReviewFilesSelection }
  // service_files belongs to the numbered Build it was opened in: build is
  // that Build's exact started_at text, which only a new numbered Build
  // changes. A successor target of that Build (a dependency update, or a
  // change added or set aside) keeps it as earlier evidence.
  | { kind: "service_files"; selection: ServiceFilesSelection; build: string; opener?: HTMLElement }
  // check_guide is How to check for the unconfirmed check opID.
  | { kind: "check_guide"; opID: string; subject: CheckSubject };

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
  const retained = createDiscardedRepairActions({
    ...host, ...host.repositoryWork, clearCandidateReview, action: (kind) => state[kind],
  });
  const reviewDiff = createReviewDiffController({
    ...host,
    canRestore: (kind) => state[kind].pending === null,
    acceptRestore: (kind) => { state[kind].error = null; },
  });
  // evidenceSeq orders every evidence change and read; a reply started
  // before a newer change is dropped.
  let evidenceSeq = 0;
  let outputRead: AbortController | undefined;
  let previewRead: AbortController | undefined;
  let reportSeq = 0;
  let sourceRead: AbortController | undefined;
  const state = {
    baseline: actionState<"start">(),
    baselinePreview: null as { opID: string; list: BaselineFailureList } | null,
    migration: actionState<"start" | "stop" | "resume" | "continue">(),
    repair: actionState<"start" | "approve" | "discard">(),
    confirmedRepairKey: null as string | null,
    cleanup: actionState<"start" | "skip" | "approve" | "discard">(),
    get discarded() { return retained.state.discarded; },
    get repairFocus() { return retained.state.repairFocus; },
    confirmedCleanupKey: null as string | null,
    evidence: null as Evidence | null,
    get diff(): RepairDiffState { return reviewDiff.diff; },
    storyReport: emptyStoryReport(),
  };
  // checks owns Confirm, Stop and Restart for the check the person acted on and its
  // notice. A confirmation closes How to check for its check.
  const checks = createCheckActions(host, (opID) => {
    if (isCheckGuideOpen(opID)) clearEvidence();
  });

  function resetSession() {
    reviewDiff.resetSession();
    reportSeq += 1;
    clearEvidence();
    clearBaselinePreview();
    state.baseline = actionState();
    state.migration = actionState();
    checks.reset();
    state.repair = actionState();
    state.confirmedRepairKey = null;
    state.cleanup = actionState();
    retained.reset();
    state.confirmedCleanupKey = null;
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

  // clearEvidence cancels reads in the discarded pane.
  function clearEvidence() {
    stopReadingOutput();
    stopReadingSource();
    evidenceSeq += 1;
    state.evidence = null;
  }

  function closeEvidence() {
    clearEvidence();
    host.render();
  }

  function shownOutput(): BaselineOutputState | undefined {
    return state.evidence?.kind === "output" ? state.evidence.output : undefined;
  }

  // isOutputOpen tells whether the side place shows this check's output.
  function isOutputOpen(opID: string): boolean {
    return shownOutput()?.opID === opID;
  }

  function closeCleanupStoryReport() {
    reportSeq += 1;
    state.storyReport = emptyStoryReport();
    host.render();
  }

  // A write may have succeeded even when its reply was lost. Read the saved
  // workspace before allowing another action, without repeating the write.
  // Replacing action state on sign-in makes old requests stop at either await.
  // settle turns a failed reply into the error it leaves, knowing whether the
  // server answered the reread.
  async function runAction<Result, Group extends "baseline" | "repair" | "cleanup" | "migration">(
    group: Group,
    step: NonNullable<(typeof state)[Group]["pending"]>,
    request: () => Promise<Outcome<Result>>,
    accept: (result: Result) => string,
    settle: (failure: Failure, reread: boolean | "outdated") => string | { warning: string } | null = (failure) => failure.message,
  ) {
    const action: ActionState<typeof step> = state[group];
    if (action.pending !== null || !host.canAct()) return;
    if (group === "baseline") checks.beginAction();
    action.pending = step;
    action.error = null;
    action.warning = undefined;
    const visit = host.visit();
    host.render();
    const result = await request();
    if (state[group] !== action) return;
    if (result.ok) {
      // accept applies the reply's effects on every page; only its words wait
      // for the visit that pressed the action.
      const status = accept(result.result);
      if (host.visit() === visit) host.announceStatus(status);
    }
    const reread = await host.rereadAfterAction();
    if (state[group] !== action) return;
    action.pending = null;
    if (!result.ok) {
      const feedback = settle(result, reread);
      if (typeof feedback === "string") action.error = feedback;
      else action.warning = feedback?.warning;
    }
    host.render();
    return result;
  }

  function runBaseline(commit: string) {
    const before = host.getAdoption()?.baseline?.op_id;
    return runAction("baseline", "start", () => host.request("run_baseline_check", { commit }),
      () => "Baseline check started.", (failure, reread) => baselineStartReply(failure, reread === true, before, commit));
  }

  // Rerun the check the owner saw, using the same in-flight guard and refresh as the first run.
  function rerunBaseline(opID: string) {
    if (checks.checkChangeFor(opID)?.pending === "retry_cleanup") return;
    const before = host.getAdoption()?.baseline;
    return runAction("baseline", "start", () => host.request("rerun_baseline_check", { op_id: opID }),
      () => "Baseline check started.", (failure, reread) =>
        baselineStartReply(failure, reread === true, opID, before?.op_id === opID ? before.commit : undefined));
  }

  // A different operation for this commit is evidence the check has started.
  function baselineStartReply(failure: Failure, reread: boolean, before: string | undefined, commit: string | undefined) {
    if (!replyUnconfirmed(failure)) return failure.message;
    const saved = reread ? host.getAdoption()?.baseline : undefined;
    if (saved !== undefined && saved.commit === commit && saved.op_id !== before) return null;
    return { warning: "Highbay didn’t get a reply. The baseline check may already have started." };
  }

  // A fresh check and cleanup retry both act on the displayed baseline.
  function retryBaselineCleanup(opID: string) {
    if (state.baseline.pending !== null) return;
    state.baseline.error = null;
    state.baseline.warning = undefined;
    return checks.retryCleanup(opID);
  }

  // How to check opens in the side place it shares with check output and
  // Reference. It stays open only while the workspace still shows its check.
  function openCheckGuide(opID: string) {
    const subject = checks.confirmationSubject(opID);
    if (subject !== undefined) showEvidence({ kind: "check_guide", opID, subject });
  }

  function isCheckGuideOpen(opID: string): boolean {
    return state.evidence?.kind === "check_guide" && state.evidence.opID === opID;
  }

  // Admit the view and its retained output together. A reported test without
  // a cursor can still show checked source, with no log request.
  function readOutput(selection: BaselineLogSelection | undefined, append = false, readThrough?: string | null): boolean {
    const evidence = state.evidence;
    if (!host.canAct() || evidence?.kind !== "output") return false;
    const current = evidence.output;
    stopReadingOutput();
    if (!append) stopReadingSource();
    const cursor = append ? current.nextCursor : selection?.kind === "test" ? selection.failure.output_cursor : undefined;
    const loading = selection?.kind !== "test" || cursor !== undefined;
    const controller = loading ? new AbortController() : undefined;
    outputRead = controller;
    const output = evidence.output = {
      ...current,
      loading,
      error: null,
      pages: append ? current.pages : [],
      nextCursor: cursor,
      selection,
      capturedBytes: append ? current.capturedBytes : 0,
      droppedBytes: append ? current.droppedBytes : 0,
      source: append ? current.source : undefined,
    };
    host.render();
    if (controller !== undefined) void readOutputPages(output, cursor, controller, readThrough);
    return true;
  }

  // Whole-log reads follow all retained cursors. Named tests read one portion
  // at a time, or replay to a saved continuation when the reader returns.
  async function readOutputPages(
    output: BaselineOutputState, cursor: string | undefined, controller: AbortController, readThrough?: string | null,
  ) {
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
      output.loading = cursor !== undefined && (wholeLog || (readThrough !== undefined && cursor !== readThrough));
      host.render();
    } while (output.loading);
    if (outputRead === controller) outputRead = undefined;
  }

  // stopReadingOutput cancels a pending page when the person leaves the log.
  function stopReadingOutput() {
    outputRead?.abort();
    outputRead = undefined;
  }

  function openOutput(
    opID: string, title: string, opener: HTMLButtonElement, details?: CheckDetails, fallbackFocus?: FocusTargetRef,
  ) {
    if (!host.canAct()) return;
    showEvidence({ kind: "output", output: { ...newOutput(opID, title), details }, opener, fallbackFocus });
    if (details === undefined) readOutput(undefined);
  }

  async function loadBaselineFailures() {
    const output = shownOutput();
    let failures = output?.failures;
    if (!host.canAct() || output === undefined || failures === undefined || failures.loading) return;
    const { opID } = output;
    const shared = state.baselinePreview?.opID === opID && state.baselinePreview.list === failures;
    if (shared && failures.page === null) {
      // Retrying the shared first page updates both the open pane and the card
      // preview from the same single read.
      return loadFirstFailurePage(opID);
    }
    const cursor = failures.page?.next_cursor;
    if (shared) {
      // Detach before loading page 2+ so later pages and page-2 errors remain
      // pane-local and never mutate the card preview's first page.
      failures = {
        page: failures.page === null ? null : { ...failures.page, failures: [...failures.page.failures] },
        loading: false,
        error: null,
      };
      output.failures = failures;
    }
    failures.loading = true;
    failures.error = null;
    host.render();
    const result = await host.request("get_baseline_test_failures", {
      op_id: opID,
      cursor,
      log_details: cursor === undefined ? true : undefined,
    });
    if (shownOutput()?.failures !== failures) return;
    failures.loading = false;
    if (result.ok) {
      failures.page = {
        ...result.result,
        log_status: result.result.log_status ?? failures.page?.log_status,
        failures: [...(failures.page?.failures ?? []), ...result.result.failures],
      };
    } else {
      failures.error = result.message;
    }
    host.render();
  }

  function clearBaselinePreview() {
    const prior = state.baselinePreview;
    previewRead?.abort();
    previewRead = undefined;
    state.baselinePreview = null;
    if (prior !== null && prior.list.loading) {
      prior.list.loading = false;
      if (shownOutput()?.failures === prior.list) void loadBaselineFailures();
    }
  }

  // loadFirstFailurePage owns the single page-1 read of named failures for the
  // current failed baseline check, serving both FailedBaselinePreview and page
  // 1 of BaselineOutputPane so opening the pane joins an in-flight read or
  // reuses its settled result/error without issuing a duplicate fetch.
  async function loadFirstFailurePage(opID: string) {
    if (!host.canAct() || opID === "") return;
    if (state.baselinePreview?.opID === opID) {
      if (state.baselinePreview.list.loading || state.baselinePreview.list.page !== null) return;
    } else {
      clearBaselinePreview();
      state.baselinePreview = { opID, list: { page: null, loading: false, error: null } };
    }
    const entry = state.baselinePreview;
    const { list } = entry;
    const controller = new AbortController();
    previewRead = controller;
    list.loading = true;
    list.error = null;
    host.render();
    const result = await host.request("get_baseline_test_failures", { op_id: opID, log_details: true }, controller.signal);
    if (controller.signal.aborted || state.baselinePreview !== entry) return;
    if (previewRead === controller) previewRead = undefined;
    list.loading = false;
    if (result.ok) {
      list.page = result.result;
    } else {
      list.error = result.message;
    }
    host.render();
  }

  // ensureBaselinePreview starts page 1 once for the displayed failed baseline
  // check and does not auto-retry on unrelated rerenders after a failure.
  function ensureBaselinePreview(opID: string) {
    if (!host.canAct() || opID === "" || state.baselinePreview?.opID === opID) return;
    return loadFirstFailurePage(opID);
  }

  // retryBaselinePreview runs an explicit user retry from FailedBaselinePreview.
  function retryBaselinePreview(opID: string) {
    if (!host.canAct() || opID === "") return;
    return loadFirstFailurePage(opID);
  }

  // Open the saved check and share the current failed-baseline first page when
  // available, joining an in-flight read or surfacing its error without
  // issuing a duplicate page-1 fetch.
  function openBaselineOutput(
    opID: string, title: string, opener: HTMLButtonElement, details?: CheckDetails, fallbackFocus?: FocusTargetRef,
  ) {
    if (!host.canAct()) return;
    const shared = state.baselinePreview?.opID === opID ? state.baselinePreview.list : undefined;
    const output = {
      ...newOutput(opID, title),
      details,
      failures: shared ?? { page: null, loading: false, error: null },
    };
    showEvidence({ kind: "output", output, opener, fallbackFocus });
    if (shared === undefined) void loadBaselineFailures();
  }

  // openBaselineTestFailure opens one concrete failed test directly to its
  // saved output and checked source while retaining the failure list for Back.
  function openBaselineTestFailure(
    opID: string, title: string, failure: BaselineTestFailure, opener: HTMLButtonElement, fallbackFocus?: FocusTargetRef,
  ) {
    if (!host.canAct()) return;
    const shared = state.baselinePreview?.opID === opID ? state.baselinePreview.list : undefined;
    const output = {
      ...newOutput(opID, title),
      failures: shared ?? { page: null, loading: false, error: null },
    };
    showEvidence({ kind: "output", output, opener, fallbackFocus });
    openBaselineFailure(failure);
  }

  // openBaselineFailure reads the exact test's output and checked source.
  // A continuation restores the previously loaded range, with null for its end.
  function openBaselineFailure(failure: BaselineTestFailure, readThrough?: string | null): boolean {
    if (!readOutput({ kind: "test", failure }, false, readThrough)) return false;
    void readBaselineSource();
    return true;
  }

  function readFullOutput() {
    return readOutput({ kind: "full" });
  }

  function returnToBaselineFailures() {
    const evidence = state.evidence;
    if (evidence?.kind !== "output") return;
    const { opID, title, failures, details } = evidence.output;
    stopReadingOutput();
    stopReadingSource();
    evidence.output = { ...newOutput(opID, title), failures, details };
    host.render();
  }

  // openAffectedFiles lets Discover replace any open evidence with the
  // selected finding or check, opening a concrete example or its file list.
  function openAffectedFiles(selection: AffectedFilesSelection) {
    if (host.canAct()) showEvidence({ kind: "affected_files", selection });
  }

  // openServiceFiles reads the source the owner explicitly opened from Build.
  function openServiceFiles(selection: ServiceFilesSelection, build: string, opener?: HTMLElement) {
    if (!host.canAct()) return;
    const active = document.activeElement;
    showEvidence({
      kind: "service_files", selection, build, opener: opener ?? (active instanceof HTMLElement ? active : undefined),
    });
  }

  // reconcileOpenBuild closes a Build files pane once the workspace reports
  // another numbered Build or none: a new check, a merge or a build set aside.
  // A successor target of the same Build keeps it.
  function reconcileOpenBuild(openBuild: WorkspaceOpenBuild | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "service_files") return;
    if (openBuild === undefined || openBuild.started_at !== evidence.build) clearEvidence();
  }

  // reconcileAffectedFiles closes the pane when a scan or baseline check
  // replaces its selection. Unmounting stops pending page and source reads.
  function reconcileAffectedFiles(adoption: WorkspaceAdoption | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "affected_files") return;
    const { selection } = evidence;
    const baseline = currentServiceImports(adoption)?.baseline;
    const current = selection.kind === "finding"
      ? adoption?.repository.findings.some(({ files }) =>
        files.type === "listed" && files.value.selection === selection.selection)
      : baseline?.op_id === selection.opID && baseline.commit === selection.commit;
    if (!current) clearEvidence();
  }

  // recheckRepositoryFindings drops reads and pages from the prior check,
  // including a local file whose path still appears after rescanning.
  function recheckRepositoryFindings(): Promise<boolean> {
    if (state.evidence?.kind === "affected_files" && state.evidence.selection.kind === "finding") closeEvidence();
    return host.refresh();
  }

  function openReviewFiles(kind: ReviewFilesSelection["kind"], id: string, opener?: HTMLElement) {
    if (!host.canAct()) return;
    const current = reviewDiff.currentCandidateDiff(kind, id);
    if (current === undefined) return;
    reviewDiff.clearRepairDiff();
    showEvidence({ kind: "review_files", finder: { kind, id, commit: current.commit, checkOpID: current.checkOpID, opener } });
  }

  function currentReviewFiles(finder: ReviewFilesSelection) {
    const current = reviewDiff.currentCandidateDiff(finder.kind, finder.id);
    return current?.commit === finder.commit && current.checkOpID === finder.checkOpID ? current : undefined;
  }

  function openFileFromReview(finder: ReviewFilesSelection, path: string) {
    const current = currentReviewFiles(finder);
    if (current === undefined || !current.files().some((file) => file.path === path)) return;
    if (finder.kind === "repair") {
      void openRepairFile({ repair_id: finder.id, candidate_commit: finder.commit, path }, finder);
    } else {
      void openCleanupSource({ cleanup_id: finder.id, candidate_commit: finder.commit, path }, current.baseCommit, finder);
    }
  }

  function backToReviewFiles(finder: ReviewFilesSelection) {
    showEvidence({ kind: "review_files", finder });
  }

  // openRepairFile requests the selected file against the exact checked commit.
  // A newer selection or workspace refresh can invalidate the request before it returns.
  async function openRepairFile(selected: GetTestRepairFileRequest, finder?: ReviewFilesSelection) {
    if (!host.canAct()) return;
    showEvidence({ kind: "repair_file", file: { selected, status: "loading" }, finder });
    const seq = evidenceSeq;
    const result = await host.request("get_test_repair_file", selected);
    if (seq !== evidenceSeq) return;
    const file: RepairFileState = result.ok
      ? { selected, status: "ready", comparison: result.result }
      : result.status === 404 || result.status === 409
        ? { selected, status: "stale" }
        : { selected, status: "unavailable", ...reviewReadFailure(result) };
    state.evidence = { kind: "repair_file", file, finder };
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
    state.evidence = { kind: "repair_file", file: evidence.file, finder: evidence.finder };
    host.render();
  }

  // openCleanupSource opens a listed deletion as it appeared at the migration commit.
  async function openCleanupSource(
    selected: GetLegacyCleanupFileSourceRequest, baseCommit: string, finder?: ReviewFilesSelection,
  ) {
    if (!host.canAct()) return;
    showEvidence({ kind: "cleanup_source", selected, baseCommit, source: { status: "loading" }, finder });
    const seq = evidenceSeq;
    const result = await host.request("get_legacy_cleanup_file_source", selected);
    if (seq !== evidenceSeq) return;
    state.evidence = { kind: "cleanup_source", selected, baseCommit, source: checkedSourceRead(result), finder };
    host.render();
  }

  // retryCheckedFile repeats the current comparison or exact source read.
  function retryCheckedFile() {
    const evidence = state.evidence;
    if (evidence?.kind === "repair_file") {
      const read = evidence.source ?? evidence.file;
      if (read.status !== "unavailable" || !read.retryable) return;
      if (evidence.source === undefined) void openRepairFile(evidence.file.selected, evidence.finder);
      else void openRepairSource();
    } else if (evidence?.kind === "cleanup_source" && evidence.source.status === "unavailable" && evidence.source.retryable) {
      void openCleanupSource(evidence.selected, evidence.baseCommit, evidence.finder);
    }
  }

  // reconcileRepairReview clears a file's bytes when the saved review no longer owns them.
  // The workspace renders after accepting the refreshed repair.
  function reconcileRepairReview(repair: TestRepair | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "repair_file" || evidence.file.status === "stale") return;
    const { selected } = evidence.file;
    if ((evidence.finder === undefined || currentReviewFiles(evidence.finder) !== undefined) &&
        repair?.repair_id === selected.repair_id &&
        repair.state !== "discarding" && repair.state !== "discarded" &&
        repair.candidate?.commit === selected.candidate_commit &&
        repair.candidate.changed_files.some((file) => file.path === selected.path)) return;
    evidenceSeq += 1;
    state.evidence = { kind: "repair_file", file: { selected, status: "stale" }, finder: evidence.finder,
      source: evidence.source === undefined ? undefined : { status: "stale" } };
  }

  // reconcileCleanupReview clears the retired source on a candidate replacement or discard.
  function reconcileCleanupReview(cleanup: LegacyCleanup | undefined) {
    const evidence = state.evidence;
    if (evidence?.kind !== "cleanup_source" || evidence.source.status === "stale") return;
    const { selected } = evidence;
    if ((evidence.finder === undefined || currentReviewFiles(evidence.finder) !== undefined) &&
        cleanup?.cleanup_id === selected.cleanup_id && cleanup.base_commit === evidence.baseCommit &&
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
    checks.reconcile(adoption, pendingChecks);
    const output = shownOutput();
    if (output?.failures !== undefined && baselineEvidenceForOperation(output.opID, adoption, repair) === undefined) {
      clearEvidence();
    }
    if (state.baselinePreview !== null &&
      (adoption?.next_action !== "fix_tests" || adoption.baseline?.op_id !== state.baselinePreview.opID)) {
      clearBaselinePreview();
    }
    const guide = state.evidence;
    if (guide?.kind === "check_guide" && !pendingChecks.includes(guide.opID)) {
      clearEvidence();
      host.announceStatus(changedCheckStatus(guide.subject));
    }
    reconcileAffectedFiles(adoption);
    reconcileRepairReview(repair);
    reconcileCleanupReview(cleanup);
    reviewDiff.reconcileWorkspace(repair, cleanup);
    const report = state.storyReport;
    if (report.runID !== null && (cleanup?.state === "discarding" || cleanup?.state === "discarded" ||
        cleanup?.candidate?.story_run_id !== report.runID)) {
      reportSeq += 1;
      state.storyReport = { ...report, runID: null, loading: false, run: null,
        error: { message: "This report no longer belongs to the current cleanup. Return to the review to open its report.", retryable: false } };
    }
  }

  // followAddress closes the side place when the workspace moves to another
  // address: what it shows belongs to the page it was opened on. A Build files
  // pane belongs to the open Build instead, so it stays while the new address
  // still shows that Build (showsOpenBuild), as when adding a change moves a
  // one-change Build to the Build address; reconcileOpenBuild ends it.
  function followAddress(from: string, to: string, toShowsOpenBuild: boolean) {
    if (from === to) return;
    reviewDiff.clearRepairDiff();
    if (state.evidence?.kind === "service_files" && toShowsOpenBuild) return;
    clearEvidence();
  }

  // Read source for the selected test without moving the saved output cursor.
  async function readBaselineSource() {
    const output = shownOutput();
    const selection = output?.selection;
    if (!host.canAct() || output === undefined || selection?.kind !== "test") return;
    const { opID } = output;
    const seq = evidenceSeq;
    stopReadingSource();
    const controller = new AbortController();
    sourceRead = controller;
    const { package: pkg, test } = selection.failure;
    output.source = { state: "loading" };
    host.render();
    const read = await host.request("get_baseline_test_source", { op_id: opID, package: pkg, test }, controller.signal);
    if (controller.signal.aborted || seq !== evidenceSeq) return;
    const shown = shownOutput();
    if (shown?.selection !== selection) return;
    sourceRead = undefined;
    shown.source = read.ok
      ? { state: "ready", result: read.result }
      : { state: "unavailable", message: read.message };
    host.render();
  }

  // stopReadingSource cancels a source fetch when the reader leaves that test.
  function stopReadingSource() {
    sourceRead?.abort();
    sourceRead = undefined;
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

  async function approveTestRepair(repairID: string, candidateCommit: string, checkOpID: string) {
    const readEvidence = reviewDiff.readAfterUnavailableApproval("repair", repairID, candidateCommit, checkOpID);
    const result = await runAction("repair", "approve", () => host.request("approve_test_repair", {
      repair_id: repairID, candidate_commit: candidateCommit, check_op_id: checkOpID,
    }), (repair) => {
      clearCandidateReview("repair", repairID);
      return repair.reason.type === "failed_baseline" ? "Baseline test repair merged." : "Update applied.";
    }, (failure, reread) => {
      const { repair } = host.getCheckedReviews();
      const sameCandidate = reread === true && repair?.repair_id === repairID && repair.candidate?.commit === candidateCommit &&
        repair.candidate.candidate_check.op_id === checkOpID;
      if (sameCandidate && (repair.state === "merging" || repair.state === "merged")) {
        clearCandidateReview("repair", repairID);
        return null;
      }
      if (sameCandidate && repair.message === failure.message) return null;
      return replyUnconfirmed(failure) ? { warning: "Highbay didn’t get a reply. The repair may already be applying." } : failure.message;
    });
    await readEvidence(result);
  }

  function setRepairConfirmed(key: string, checked: boolean) {
    state.confirmedRepairKey = checked ? key : null;
    host.render();
  }

  function startMigration(payload: Operations["start_repository_migration"]["request"]) {
    return runAction("migration", "start", () => host.request("start_repository_migration", payload),
      (migration) => migration.state === "stopped" ? "This migration was stopped." : "Migration saved.");
  }

  function stopMigration(changeID: string) {
    return runAction("migration", "stop", () => host.request("stop_repository_migration", { change_id: changeID }),
      () => "Migration stopped.");
  }

  function resumeMigration(changeID: string) {
    return runAction("migration", "resume", () => host.request("resume_repository_migration", { change_id: changeID }),
      () => "Migration status updated.");
  }

  // continueMigration asks the Architect to plan a migration whose checks
  // passed on commit, naming the saved feature or the standalone migration.
  // A refusal of a page that no longer matched leaves no error once the card
  // shows the current step (continueError).
  function continueMigration(changeID: string, commit: string) {
    return runAction("migration", "continue",
      () => host.request("continue_repository_design", { change_id: changeID, commit }),
      () => "The Architect was notified.", (failure, reread) => continueError(failure, reread !== false));
  }

  function startLegacyCleanup(migrationChangeID: string) {
    return runAction("cleanup", "start", () => host.request("start_legacy_cleanup", { migration_change_id: migrationChangeID }),
      () => "Legacy cleanup started.");
  }

  function skipLegacyCleanup(migrationChangeID: string) {
    return runAction("cleanup", "skip", () => host.request("skip_legacy_cleanup", { migration_change_id: migrationChangeID }),
      (migration) => migration.feature_change_id === undefined ? "Legacy code kept." : "Legacy code kept. Your saved feature is ready to start.");
  }

  async function approveLegacyCleanup(cleanupID: string, candidateCommit: string, checkOpID: string) {
    const readEvidence = reviewDiff.readAfterUnavailableApproval("cleanup", cleanupID, candidateCommit, checkOpID);
    const result = await runAction("cleanup", "approve", () => host.request("approve_legacy_cleanup", {
      cleanup_id: cleanupID, candidate_commit: candidateCommit, check_op_id: checkOpID,
    }), () => {
      clearCandidateReview("cleanup", cleanupID);
      return "Legacy cleanup applied.";
    }, (failure, reread) => {
      const { cleanup } = host.getCheckedReviews();
      const sameCandidate = reread === true && cleanup?.cleanup_id === cleanupID && cleanup.candidate?.commit === candidateCommit &&
        cleanup.candidate.module_check.op_id === checkOpID;
      if (sameCandidate && (cleanup.state === "merging" || cleanup.state === "merged")) {
        clearCandidateReview("cleanup", cleanupID);
        return null;
      }
      if (sameCandidate && cleanup.message === failure.message) return null;
      return replyUnconfirmed(failure) ? { warning: "Highbay didn’t get a reply. The cleanup may already be applying." } : failure.message;
    });
    await readEvidence(result);
  }

  function clearCandidateReview(kind: "repair" | "cleanup", subjectID: string) {
    if (kind === "repair") state.confirmedRepairKey = null;
    else state.confirmedCleanupKey = null;
    reviewDiff.clearCandidateReview(kind, subjectID);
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
      state.storyReport = { open: true, runID, loading: false, run: null, error: reviewReadFailure(result) };
      host.render();
      return;
    }
    state.storyReport = { open: true, runID, loading: false, run: result.result, error: null };
    host.render();
  }

  // retryCleanupStoryReport repeats only the report read the owner opened.
  function retryCleanupStoryReport() {
    const report = state.storyReport;
    if (report.runID !== null && !report.loading && report.error?.retryable) void openCleanupStoryReport(report.runID);
  }

  return {
    state,
    // Opening a result replaces the pane's local focus even for the same check.
    get evidenceVersion() { return evidenceSeq; },
    resetSession,
    closeEvidence,
    isOutputOpen,
    openAffectedFiles,
    reconcileWorkspace,
    recheckRepositoryFindings,
    openReviewFiles,
    currentReviewFiles,
    openFileFromReview,
    backToReviewFiles,
    openRepairFile,
    openServiceFiles,
    reconcileOpenBuild,
    reopenCheckedReview,
    openRepairSource,
    retryCheckedFile,
    showRepairComparison,
    openCleanupSource,
    followAddress,
    runBaseline,
    rerunBaseline,
    retryBaselineCleanup,
    startMigration,
    stopMigration,
    resumeMigration,
    continueMigration,
    beginCheckAction: checks.beginAction,
    confirmationFor: checks.confirmationFor,
    confirmCheckStopped: checks.confirmCheckStopped,
    stopCheck: checks.stopCheck,
    restartCheck: checks.restartCheck,
    takeRestartFocus: checks.takeRestartFocus,
    takeRestartedNoticeFocus: checks.takeRestartedNoticeFocus,
    checkNotice: checks.checkNotice,
    takeCheckNoticeFocus: checks.takeCheckNoticeFocus,
    checkChangeFor: checks.checkChangeFor,
    openCheckGuide,
    isCheckGuideOpen,
    openOutput,
    ensureBaselinePreview,
    retryBaselinePreview,
    openBaselineOutput,
    openBaselineTestFailure,
    returnToBaselineFailures,
    loadBaselineFailures,
    openBaselineFailure,
    readFullOutput,
    readBaselineSource,
    loadMoreOutput,
    startTestRepair,
    approveTestRepair,
    discardTestRepair: retained.discardTestRepair,
    setRepairConfirmed,
    startLegacyCleanup,
    skipLegacyCleanup,
    approveLegacyCleanup,
    discardLegacyCleanup: retained.discardLegacyCleanup,
    reopenDiscardedRepair: retained.reopenDiscardedRepair,
    checkReopenedRepair: retained.checkReopenedRepair,
    discardNotice: retained.discardNotice,
    openDiscardedRepairs: retained.openDiscardedRepairs,
    focusRepairTarget: retained.focusRepairTarget,
    openDiscardRemoval: retained.openDiscardRemoval,
    closeDiscardRemoval: retained.closeDiscardRemoval,
    confirmDiscardRemoval: retained.confirmDiscardRemoval,
    checkDiscardRemoval: retained.checkDiscardRemoval,
    discardRemovalNotice: retained.discardRemovalNotice,
    setCleanupConfirmed,
    openCleanupStoryReport,
    retryCleanupStoryReport,
    closeCleanupStoryReport,
    openRepairDiff: reviewDiff.openRepairDiff,
    openDiffFile: reviewDiff.openDiffFile,
    closeDiffFile: reviewDiff.closeDiffFile,
    openCleanupDiff: reviewDiff.openCleanupDiff,
    canOpenCandidateDiff: reviewDiff.canOpenCandidateDiff,
    candidateDiffProblem: reviewDiff.candidateDiffProblem,
    restoreCandidateDiff: reviewDiff.restoreCandidateDiff,
    readRestoredDiff: reviewDiff.readRestoredDiff,
    refreshDiffReview: reviewDiff.refreshDiffReview,
    loadMoreRepairDiff: reviewDiff.loadMoreRepairDiff,
    reloadRepairDiff: reviewDiff.reloadRepairDiff,
    retryRepairDiff: reviewDiff.retryRepairDiff,
    closeRepairDiff: reviewDiff.closeRepairDiff,
  };
}

export type AdoptionController = ReturnType<typeof createAdoptionController>;
