// Complete overlap review for a Design update whose changes intersect with the
// current proposal: renders inside the shared side DetailPane so the file list,
// single-row version selector, default diff, and pinned Proceed/Stop footer
// stay immediately visible without duplicating the file list in History.
import React, { useEffect, useId, useRef, useState } from "react";
import { shortCommit } from "../../domain/adoption";
import {
  designUpdateConflictAttention, settledConflictRefreshMessage,
  type DesignUpdateConflictAttention, type SettledDesignConflict,
} from "../../domain/design-note";
import type {
  DesignOverlapDetail, DesignOverlapFile, DesignOverlapSource, DesignUpdate, FileText, Operations,
} from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";
import {
  Button, FileComparison, FileReviewRows, FileVersion, LinkButton, Select,
  WorkspaceWriteButton, type ActionAvailability, type FileReviewEntry, type SelectOption,
} from "../../ui";

type ConflictChoice = Operations["resolve_design_update"]["request"]["resolution"];
type StartingResultKind = DesignOverlapFile["starting_result"];

interface OverlapSourceChoice {
  readonly selector: string;
  readonly label: string;
  readonly absent: string;
}

type OverlapDetailState =
  | { kind: "idle" }
  | { kind: "loading"; updateID: string; revision: string; path: string }
  | { kind: "ready"; updateID: string; revision: string; path: string; detail: DesignOverlapDetail }
  | { kind: "failed"; updateID: string; revision: string; path: string; message: string; recovery: "reopen" | "retry" | "none" };

interface PagedTextState {
  key: string;
  text: string;
  contentType: "pending" | "text" | "absent" | "omitted";
  omittedReason?: Extract<FileText["content"], { type: "omitted" }>["value"];
  nextCursor?: string;
  paged: boolean;
  loading: boolean;
  error: string | null;
  recovery: "reopen" | "retry" | "none";
}

interface OverlapCopy {
  countLine: string;
  paneSub: React.ReactNode;
  lead: string;
  footerHelp: string;
  replacedNote: string;
  proceedLabel: string;
  stopLabel: string;
}

// OverlapReviewPresentation holds the DetailPane chrome, body, and pinned footer
// produced by useDesignUpdateConflict for the active overlapping update.
export interface OverlapReviewPresentation {
  readonly title: string;
  readonly sub: React.ReactNode;
  readonly headerAction?: React.ReactNode;
  readonly sourcePositionKey: string;
  readonly body: React.ReactNode;
  readonly footer: React.ReactNode;
}

const STARTING_RESULT_LABEL: Record<StartingResultKind, string> = {
  file: "Updates file",
  empty_file: "Leaves empty file",
  replaced_file: "Replaces whole file",
  restored_file: "Restores deleted file",
  restored_empty_file: "Restores empty file",
  deleted: "Deletes file",
};

/** buildSourceChoices turns the server's ordered source list into Before/After choices using opaque selectors verbatim. */
function buildSourceChoices(sources: readonly DesignOverlapSource[]): OverlapSourceChoice[] {
  const choices: OverlapSourceChoice[] = [];
  for (const source of sources) {
    choices.push(
      {
        selector: source.before,
        label: `Before: ${source.name}`,
        absent: `This file wasn’t present before ${source.name}.`,
      },
      {
        selector: source.after,
        label: `After: ${source.name}`,
        absent: `This file isn’t present after ${source.name}.`,
      },
    );
  }
  return choices;
}

/** startingResultNote explains destructive or whole-file server effects directly from the server descriptor. */
function startingResultNote(effect: StartingResultKind, copy: OverlapCopy): string | null {
  switch (effect) {
    case "replaced_file":
      return copy.replacedNote;
    case "empty_file":
      return "The starting copy leaves this file empty.";
    case "restored_file":
      return "The starting copy restores this file, which was deleted in the current proposal.";
    case "restored_empty_file":
      return "The starting copy restores this file as an empty file.";
    case "deleted":
      return "The starting copy deletes this file.";
    case "file":
      return null;
  }
}

/** overlapCopy derives concise, evidence-first headings, labels, and actions from the update input. */
function overlapCopy(input: DesignUpdate["input"], fileCount: number): OverlapCopy {
  const plural = fileCount === 1 ? "file conflicts" : "files conflict";
  const footerHelp =
    "Stop keeps your current proposal. Before agreeing, check that the new proposal keeps the edits you want.";
  const startingAction = fileCount === 1 ? "Use this starting file" : `Use these ${fileCount} starting files`;
  switch (input.kind) {
    case "project_refresh": {
      const commit = shortCommit(input.source.project_commit);
      const earlierCount = input.source.earlier_revisions.length;
      if (earlierCount > 0) {
        const earlierLabel = earlierCount === 1 ? "1 earlier request" : `${earlierCount} earlier requests`;
        const lead = earlierCount === 1
          ? "Where changes conflict, the project and earlier request replace your current proposal. Highbay applies project changes first, then the earlier request, replacing earlier conflicts. You’ll review the new proposal before agreeing."
          : "Where changes conflict, the project and earlier requests replace your current proposal. Highbay applies project changes first, then earlier requests in order, each replacing earlier conflicts. You’ll review the new proposal before agreeing.";
        return {
          countLine: `${fileCount} ${plural} with the updated sources.`,
          paneSub: <>Request to update proposal · Project commit <code title={input.source.project_commit}>{commit}</code> and {earlierLabel}</>,
          lead,
          footerHelp,
          replacedNote: "Both sides added this file; the starting copy replaces your file with the last applied source.",
          proceedLabel: startingAction,
          stopLabel: "Stop refresh",
        };
      }
      return {
        countLine: `${fileCount} ${plural} with the project.`,
        paneSub: <>Request to update proposal · Project commit <code title={input.source.project_commit}>{commit}</code></>,
        lead: "The Architect starts with the project’s version on conflicting lines. You’ll review the new proposal before agreeing.",
        footerHelp,
        replacedNote: "Both sides added this file; the starting copy replaces it with the project’s file.",
        proceedLabel: startingAction,
        stopLabel: "Stop refresh",
      };
    }
    case "document_edit":
      return {
        countLine: `${fileCount} ${plural} with the current proposal.`,
        paneSub: "Saved design edit",
        lead: "The Architect starts with your saved edit on conflicting lines. You’ll review the new proposal before agreeing.",
        footerHelp,
        replacedNote: "Both sides added this file; the starting copy replaces it with your saved edit.",
        proceedLabel: startingAction,
        stopLabel: "Stop edit",
      };
    default:
      return {
        countLine: `${fileCount} ${plural} with the current proposal.`,
        paneSub: "Undo an update",
        lead: "For conflicting lines, the Architect starts with the text from before this update. You’ll review the new proposal before agreeing.",
        footerHelp,
        replacedNote: "Both sides added this file; the starting copy replaces it with the version from before this update.",
        proceedLabel: fileCount === 1 ? "Continue undo" : `Continue undo (${fileCount} files)`,
        stopLabel: "Stop undo",
      };
  }
}

/** conflictTimelineSummary produces the compact count line shown inside History without duplicating file rows. */
export function conflictTimelineSummary(
  input: DesignUpdate["input"],
  attention: DesignUpdateConflictAttention,
): string {
  if (attention.kind === "conflict_unavailable") return attention.reason;
  return overlapCopy(input, attention.files.length).countLine;
}

/** useDesignUpdateConflict owns per-file reads, paged text reads, and pinned decision controls for one active conflict review. */
export function useDesignUpdateConflict({
  changeID,
  update,
  error,
  settled,
  request,
  availability,
  actionBusy,
  refreshing = false,
  onResolve,
  onRefresh,
  onOpenHistory,
}: {
  changeID: string;
  update: DesignUpdate | undefined;
  error: string | null;
  settled?: SettledDesignConflict;
  request?: WorkspaceRequest;
  availability?: ActionAvailability;
  actionBusy: boolean;
  refreshing?: boolean;
  onResolve: (
    updateID: string,
    requestRevision: string,
    resolution: ConflictChoice,
    conflictKind: DesignUpdateConflictAttention["kind"],
  ) => void;
  onRefresh?: () => Promise<boolean> | void;
  onOpenHistory?: () => void;
}): OverlapReviewPresentation | null {
  const versionSelectID = useId();
  const attention = designUpdateConflictAttention(update);
  const updateID = update?.update_id ?? "";
  const revision = attention?.request_revision ?? "";
  const files = attention?.kind === "conflict" ? attention.files : [];

  const [selectedPath, setSelectedPath] = useState<string>("");
  const [viewSelection, setViewSelection] = useState<{ fileKey: string; view: string }>({ fileKey: "", view: "diff" });
  const [detailAttempt, setDetailAttempt] = useState(0);
  const [pageAttempt, setPageAttempt] = useState(0);
  const [detailState, setDetailState] = useState<OverlapDetailState>({ kind: "idle" });
  const [pagedState, setPagedState] = useState<PagedTextState | null>(null);
  const [showSavedDoc, setShowSavedDoc] = useState(false);
  const pageAbortRef = useRef<AbortController | null>(null);

  const activePath = attention?.kind === "conflict"
    ? (files.some((file) => file.path === selectedPath) ? selectedPath : (files[0]?.path ?? ""))
    : "";
  const activeFile = files.find((file) => file.path === activePath);
  const sourceChoices = buildSourceChoices(activeFile?.sources ?? []);
  const viewOptions: readonly SelectOption[] = [
    { value: "diff", label: "Changes from current proposal" },
    { value: "starting_result", label: "Starting file" },
    { value: "current", label: "Current proposal" },
    ...sourceChoices.map((choice) => ({ value: choice.selector, label: choice.label })),
  ];
  const activeFileKey = activePath === "" ? "" : `${updateID}:${revision}:${activePath}`;
  const activeView = viewSelection.fileKey === activeFileKey &&
    viewOptions.some((option) => option.value === viewSelection.view)
    ? viewSelection.view : "diff";

  // Fetch the bounded comparison for the selected overlapping path on demand;
  // abort any in-flight read when switching files, changing revisions, or closing the review.
  useEffect(() => {
    if (request === undefined || attention?.kind !== "conflict" || activePath === "") {
      setDetailState({ kind: "idle" });
      return;
    }
    const controller = new AbortController();
    setDetailState({ kind: "loading", updateID, revision, path: activePath });
    void request("get_design_update_conflict_file", {
      change_id: changeID,
      update_id: updateID,
      request_revision: revision,
      path: activePath,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) {
        setDetailState({ kind: "ready", updateID, revision, path: activePath, detail: result.result });
        return;
      }
      const stale = result.status === 409 || result.body?.name === "conflict" ||
        result.status === 404 || result.body?.name === "not_found";
      if (stale) void onRefresh?.();
      const recovery = stale ? "reopen"
        : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
      setDetailState({ kind: "failed", updateID, revision, path: activePath, message: result.message, recovery });
    });
    return () => controller.abort();
  }, [request, changeID, updateID, revision, attention?.kind, activePath, detailAttempt, onRefresh]);

  const matchesCurrent = detailState.kind !== "idle" &&
    detailState.updateID === updateID && detailState.revision === revision && detailState.path === activePath;
  const activeDetail = matchesCurrent && detailState.kind === "ready" ? detailState.detail : undefined;
  const loadingCurrent = attention?.kind === "conflict" && request !== undefined && activePath !== "" &&
    (!matchesCurrent || detailState.kind === "loading");
  const failedCurrent = matchesCurrent && detailState.kind === "failed" ? detailState : undefined;

  const activeSourceChoice = sourceChoices.find((choice) => choice.selector === activeView);
  const activeDetailVersion: FileText | undefined = activeDetail === undefined ? undefined
    : activeView === "starting_result" ? activeDetail.starting_result
    : activeView === "current" ? activeDetail.current
    : undefined;
  const tooLargeInitial = activeDetailVersion !== undefined &&
    activeDetailVersion.content.type === "omitted" && activeDetailVersion.content.value === "too_large";
  const activeTextVersion: string | null = activeDetail === undefined ? null
    : activeSourceChoice !== undefined ? activeSourceChoice.selector
    : tooLargeInitial ? activeView
    : null;
  const activePagedKey = activeTextVersion === null || activeFileKey === "" ? "" : `${activeFileKey}:${activeTextVersion}`;

  // Load page 1 automatically for any selected source version or a too-large
  // current/starting file; abort in-flight page reads on view/file/revision change or unmount.
  useEffect(() => {
    pageAbortRef.current?.abort();
    pageAbortRef.current = null;
    if (activeTextVersion === null || request === undefined || attention?.kind !== "conflict") {
      setPagedState(null);
      return;
    }
    const controller = new AbortController();
    pageAbortRef.current = controller;
    setPagedState({
      key: activePagedKey, text: "", contentType: "pending", paged: tooLargeInitial,
      loading: true, error: null, recovery: "none",
    });
    void request("get_design_update_conflict_text", {
      change_id: changeID,
      update_id: updateID,
      request_revision: revision,
      path: activePath,
      version: activeTextVersion,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (!result.ok) {
        const stale = result.status === 409 || result.body?.name === "conflict" ||
          result.status === 404 || result.body?.name === "not_found";
        if (stale) void onRefresh?.();
        const recovery = stale ? "reopen"
          : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
        setPagedState({
          key: activePagedKey, text: "", contentType: "pending", paged: tooLargeInitial,
          loading: false, error: result.message, recovery,
        });
        return;
      }
      const { content, next_cursor: nextCursor } = result.result;
      if (content.content.type === "text") {
        setPagedState({
          key: activePagedKey, text: content.content.value, contentType: "text", nextCursor,
          paged: tooLargeInitial || nextCursor !== undefined, loading: false, error: null, recovery: "none",
        });
      } else if (content.content.type === "absent") {
        setPagedState({
          key: activePagedKey, text: "", contentType: "absent", paged: false,
          loading: false, error: null, recovery: "none",
        });
      } else {
        setPagedState({
          key: activePagedKey, text: "", contentType: "omitted", omittedReason: content.content.value,
          paged: false, loading: false, error: null, recovery: "none",
        });
      }
    });
    return () => {
      controller.abort();
      if (pageAbortRef.current === controller) pageAbortRef.current = null;
    };
  }, [activeTextVersion, tooLargeInitial, request, changeID, updateID, revision, attention?.kind, activePath, activePagedKey, pageAttempt, onRefresh]);

  if (update === undefined || attention === undefined) return null;

  const copy = overlapCopy(update.input, attention.kind === "conflict" ? files.length : 1);
  const headerAction = onOpenHistory === undefined ? undefined : (
    <LinkButton variant="text" onClick={onOpenHistory}>History</LinkButton>
  );

  // When a submitted choice or 409 could not refresh History, replace the
  // submit buttons with a safe read-only Refresh control so the UI never
  // invites a duplicate submission.
  const settledMatch = settled !== undefined && settled.updateID === updateID && settled.revision === revision
    ? settled : undefined;

  if (attention.kind === "conflict_unavailable") {
    const unavailableBody = (
      <section className="overlap-review" aria-label="Overlap review unavailable">
        {error === null ? null : <p className="overlap-alert" role="alert">{error}</p>}
        {attention.path === undefined ? null : (
          <p className="overlap-unavailable-path"><code>{attention.path}</code></p>
        )}
        <p>{attention.reason}</p>
        {update.input.kind !== "document_edit" ? null : (
          <div className="overlap-saved-doc">
            <LinkButton variant="text" aria-expanded={showSavedDoc} onClick={() => setShowSavedDoc(!showSavedDoc)}>
              {showSavedDoc ? "Hide saved text" : "Read saved text"}
            </LinkButton>
            {!showSavedDoc ? null : (
              <div className="words"><pre tabIndex={0}><code>{update.input.markdown}</code></pre></div>
            )}
          </div>
        )}
      </section>
    );
    const unavailableFooter = settledMatch !== undefined ? (
      <SettledRefreshFooter settled={settledMatch} availability={availability} refreshing={refreshing} onRefresh={onRefresh} />
    ) : (
      <>
        <div className="request-actions">
          <WorkspaceWriteButton
            variant="secondary"
            availability={availability}
            disabled={actionBusy}
            onClick={() => onResolve(updateID, revision, "stop", "conflict_unavailable")}
          >
            {copy.stopLabel}
          </WorkspaceWriteButton>
        </div>
        <p className="overlap-foot-help">Stop keeps your current proposal.</p>
      </>
    );
    return {
      title: "Conflict review unavailable",
      sub: copy.paneSub,
      headerAction,
      sourcePositionKey: `${updateID}:${revision}:unavailable`,
      body: unavailableBody,
      footer: unavailableFooter,
    };
  }

  const currentPaged = pagedState !== null && pagedState.key === activePagedKey ? pagedState : null;
  const pagedLoadingInitial = activeTextVersion !== null && request !== undefined &&
    (currentPaged === null || (currentPaged.loading && currentPaged.contentType === "pending"));
  const pagedFailed = activeTextVersion !== null && currentPaged !== null && currentPaged.error !== null;

  async function loadNextPage() {
    if (request === undefined || activeTextVersion === null || currentPaged === null ||
      currentPaged.loading || currentPaged.nextCursor === undefined) return;
    const cursor = currentPaged.nextCursor;
    const key = activePagedKey;
    pageAbortRef.current?.abort();
    const controller = new AbortController();
    pageAbortRef.current = controller;
    setPagedState((prev) => prev === null || prev.key !== key ? prev : {
      ...prev, loading: true, error: null, recovery: "none",
    });
    const result = await request("get_design_update_conflict_text", {
      change_id: changeID,
      update_id: updateID,
      request_revision: revision,
      path: activePath,
      version: activeTextVersion,
      cursor,
    }, controller.signal);
    if (controller.signal.aborted) return;
    if (!result.ok) {
      const stale = result.status === 409 || result.body?.name === "conflict" ||
        result.status === 404 || result.body?.name === "not_found";
      if (stale) void onRefresh?.();
      const recovery = stale ? "reopen"
        : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
      setPagedState((prev) => prev === null || prev.key !== key ? prev : {
        ...prev, loading: false, error: result.message, recovery,
      });
      return;
    }
    const { content, next_cursor: nextCursor } = result.result;
    setPagedState((prev) => prev === null || prev.key !== key ? prev : {
      ...prev,
      text: content.content.type === "text" ? prev.text + content.content.value : prev.text,
      contentType: content.content.type === "text" ? "text" : prev.contentType,
      nextCursor,
      paged: true,
      loading: false,
      error: null,
      recovery: "none",
    });
  }

  const proceedHeldReason = loadingCurrent || pagedLoadingInitial
    ? "Wait for the selected file comparison to finish loading, or stop to keep the current proposal."
    : failedCurrent !== undefined || pagedFailed
      ? "Retry or inspect an available comparison before continuing, or stop to keep the current proposal."
      : null;

  const entries: FileReviewEntry[] = files.map((file) => ({
    key: file.path,
    name: file.path,
    status: STARTING_RESULT_LABEL[file.starting_result],
  }));
  const effectNote = activeFile === undefined ? null : startingResultNote(activeFile.starting_result, copy);
  const scrollableList = files.length > 4;

  function renderPagedText(versionKey: string, name: string, absent: string) {
    if (request === undefined) {
      return <p>Open this overlap in Highbay to inspect this version.</p>;
    }
    const state = activeTextVersion === versionKey ? currentPaged : null;
    const renderedVersion: FileText | null = state === null ? null
      : state.contentType === "text"
        ? { content: { type: "text", value: state.text } }
        : state.contentType === "absent"
          ? { content: { type: "absent", value: {} } }
          : state.contentType === "omitted" && state.omittedReason !== undefined
            ? { content: { type: "omitted", value: state.omittedReason } }
            : null;
    return (
      <div className="overlap-paged">
        {renderedVersion === null && (state === null || state.loading) ? <p role="status">Loading file text…</p> : null}
        {renderedVersion === null ? null : <FileVersion name={name} version={renderedVersion} absent={absent} />}
        {state === null || state.error === null ? null : (
          <div className="overlap-error">
            <p role="alert">{state.error}</p>
            {state.recovery === "retry" ? (
              <LinkButton variant="text" onClick={() => {
                if (state.contentType === "pending") setPageAttempt((count) => count + 1);
                else void loadNextPage();
              }}>Try again</LinkButton>
            ) : null}
          </div>
        )}
        {state === null || state.contentType !== "text" ? null : (
          state.nextCursor !== undefined ? (
            <div className="overlap-paging">
              <Button variant="secondary" busy={state.loading} onClick={() => void loadNextPage()}>
                {state.loading ? "Loading…" : "Load more"}
              </Button>
              <p role="status">More of this file remains.</p>
            </div>
          ) : state.paged ? (
            <div className="overlap-paging">
              <p role="status">End of file.</p>
            </div>
          ) : null
        )}
      </div>
    );
  }

  function renderVersionContent(versionKey: "starting_result" | "current", name: string, initial: FileText, absent: string) {
    if (initial.content.type !== "omitted" || initial.content.value !== "too_large") {
      return <FileVersion name={name} version={initial} absent={absent} />;
    }
    return renderPagedText(versionKey, name, absent);
  }

  function renderEvidence(detail: DesignOverlapDetail) {
    if (activeView === "diff") {
      if (detail.patch.content.type === "omitted" && detail.patch.content.value === "too_large") {
        return (
          <p>
            This diff is too large to display at once. Choose <strong>Starting file</strong>,{" "}
            <strong>Current proposal</strong>, or a source version above to inspect the full text in pages.
          </p>
        );
      }
      if (detail.patch.content.type === "unchanged") {
        return <p>The starting file matches the current proposal.</p>;
      }
      return <FileComparison label={`Changes from current proposal: ${detail.path}`} patch={detail.patch} hideHeading />;
    }
    if (activeView === "starting_result") {
      return renderVersionContent(
        "starting_result",
        `Starting file: ${detail.path}`,
        detail.starting_result,
        "This file will be deleted from the starting copy.",
      );
    }
    if (activeView === "current") {
      return renderVersionContent(
        "current",
        `Current proposal: ${detail.path}`,
        detail.current,
        "This file isn’t in the current proposal.",
      );
    }
    if (activeSourceChoice !== undefined) {
      return renderPagedText(
        activeSourceChoice.selector,
        `${activeSourceChoice.label}: ${detail.path}`,
        activeSourceChoice.absent,
      );
    }
    return null;
  }

  const body = (
    <section className="overlap-review" aria-label="Overlapping files review">
      {error === null ? null : <p className="overlap-alert" role="alert">{error}</p>}
      <p className="overlap-lead">{copy.lead}</p>
      <div
        className="overlap-file-list"
        data-scrollable={scrollableList ? "true" : undefined}
        role={scrollableList ? "region" : undefined}
        aria-label={scrollableList ? "Conflicting files list" : undefined}
        tabIndex={scrollableList ? 0 : undefined}
      >
        <FileReviewRows
          label="Conflicting files"
          files={entries}
          selectedKey={activePath}
          availability={availability}
          onOpen={(key) => setSelectedPath(key)}
        />
      </div>
      {activePath === "" ? null : (
        <div className="overlap-evidence">
          <div className="overlap-view-bar">
            <label className="overlap-view-label" htmlFor={versionSelectID}>View</label>
            <Select
              id={versionSelectID}
              size="sm"
              aria-label={`Version to view for ${activePath}`}
              value={activeView}
              options={viewOptions}
              onValueChange={(next) => {
                if (viewOptions.some((option) => option.value === next)) {
                  setViewSelection({ fileKey: activeFileKey, view: next });
                }
              }}
            />
          </div>
          {effectNote === null ? null : <p className="overlap-note">{effectNote}</p>}
          {loadingCurrent ? (
            <p role="status">Loading comparison…</p>
          ) : failedCurrent !== undefined ? (
            <div className="overlap-error">
              <p role="alert">{failedCurrent.message}</p>
              {failedCurrent.recovery === "retry" ? (
                <LinkButton variant="text" onClick={() => setDetailAttempt((count) => count + 1)}>Try again</LinkButton>
              ) : null}
            </div>
          ) : activeDetail !== undefined ? (
            renderEvidence(activeDetail)
          ) : null}
        </div>
      )}
    </section>
  );

  const footer = settledMatch !== undefined ? (
    <SettledRefreshFooter settled={settledMatch} availability={availability} refreshing={refreshing} onRefresh={onRefresh} />
  ) : (
    <>
      {proceedHeldReason === null ? null : <p className="overlap-foot-help" role="status">{proceedHeldReason}</p>}
      <div className="request-actions">
        <WorkspaceWriteButton
          variant="secondary"
          availability={availability}
          disabled={actionBusy || proceedHeldReason !== null}
          onClick={() => onResolve(updateID, revision, "proceed", "conflict")}
        >
          {copy.proceedLabel}
        </WorkspaceWriteButton>
        <WorkspaceWriteButton
          variant="ghost"
          availability={availability}
          disabled={actionBusy}
          onClick={() => onResolve(updateID, revision, "stop", "conflict")}
        >
          {copy.stopLabel}
        </WorkspaceWriteButton>
      </div>
      <p className="overlap-foot-help">{copy.footerHelp}</p>
    </>
  );

  return {
    title: files.length === 1 ? "1 conflicting file" : `${files.length} conflicting files`,
    sub: copy.paneSub,
    headerAction,
    sourcePositionKey: `${activeFileKey}:${activeView}`,
    body,
    footer,
  };
}

/** SettledRefreshFooter keeps saved or stale choices read-only until History refreshes cleanly. */
function SettledRefreshFooter({
  settled, availability, refreshing, onRefresh,
}: {
  settled: SettledDesignConflict;
  availability?: ActionAvailability;
  refreshing: boolean;
  onRefresh?: () => Promise<boolean> | void;
}) {
  return (
    <>
      <p className="overlap-foot-help" role="status">
        {settledConflictRefreshMessage(settled.outcome)}
      </p>
      {onRefresh === undefined ? null : (
        <div className="request-actions">
          <Button variant="secondary" disabled={availability === "unavailable"} busy={refreshing} onClick={() => void onRefresh()}>
            Refresh History
          </Button>
        </div>
      )}
    </>
  );
}
