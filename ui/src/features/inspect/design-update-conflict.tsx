// Complete overlap review for a Design update whose changes intersect with the
// current proposal: renders inside the shared side DetailPane so the file list,
// single-row version selector, default diff, and pinned Proceed/Stop footer
// stay immediately visible without duplicating the file list in History.
import React, { useEffect, useId, useRef, useState } from "react";
import { shortCommit } from "../../domain/adoption";
import {
  designUpdateConflictAttention, type DesignUpdateConflictAttention, type SettledDesignConflict,
} from "../../domain/design-note";
import type {
  DesignOverlapDetail, DesignOverlapFile, DesignUpdate, FileText, Operations,
} from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";
import {
  Button, FileComparison, FileReviewRows, FileVersion, LinkButton, Select,
  WorkspaceWriteButton, type ActionAvailability, type FileReviewEntry, type SelectOption,
} from "../../ui";

type ConflictChoice = Operations["resolve_design_update"]["request"]["resolution"];
type OverlapVersionKey = Operations["get_design_update_conflict_text"]["request"]["version"];
type OverlapViewID = "diff" | OverlapVersionKey;
type StartingResultKind = DesignOverlapFile["starting_result"];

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
  loading: boolean;
  error: string | null;
  recovery: "reopen" | "retry" | "none";
}

interface OverlapCopy {
  countLine: string;
  paneSub: React.ReactNode;
  lead: string;
  footerHelp: string;
  incomingLabel: string;
  incomingAbsent: string;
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
  file: "Updated file",
  empty_file: "Leaves empty file",
  replaced_file: "Replaces whole file",
  restored_file: "Restores deleted file",
  restored_empty_file: "Restores empty file",
  deleted: "Deleted",
};

const VERSION_KEYS: ReadonlySet<string> = new Set<OverlapVersionKey>([
  "starting_result", "current", "incoming", "base",
]);

/** isOverlapVersionKey narrows a selector value to a bounded file version. */
function isOverlapVersionKey(value: string): value is OverlapVersionKey {
  return VERSION_KEYS.has(value);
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
  switch (input.kind) {
    case "project_refresh": {
      const commit = shortCommit(input.source.project_commit);
      return {
        countLine: `${fileCount} ${plural} with the project.`,
        paneSub: <>Request to update proposal · Project commit <code title={input.source.project_commit}>{commit}</code></>,
        lead: "The Architect starts with the project’s version on conflicting lines. You’ll review the new proposal before agreeing.",
        footerHelp: "Stop keeps the current proposal. Need both changes? Use Request a change on the new proposal, or coordinate in Project channel.",
        incomingLabel: `Project commit ${commit}`,
        incomingAbsent: `This file isn’t in project commit ${commit}.`,
        replacedNote: "Both sides added this file; the starting copy replaces it with the project’s file.",
        proceedLabel: fileCount === 1 ? "Use this starting file" : `Use these ${fileCount} starting files`,
        stopLabel: "Stop refresh",
      };
    }
    case "document_edit":
      return {
        countLine: `${fileCount} ${plural} with the current proposal.`,
        paneSub: "Saved design edit",
        lead: "The Architect starts with your saved edit on conflicting lines. You’ll review the new proposal before agreeing.",
        footerHelp: "Stop keeps the current proposal. Need both changes? Use Request a change on the new proposal.",
        incomingLabel: "Your saved edit",
        incomingAbsent: "Your saved edit removes this file.",
        replacedNote: "Both sides added this file; the starting copy replaces it with your saved edit.",
        proceedLabel: "Apply merged file",
        stopLabel: "Stop edit",
      };
    default:
      return {
        countLine: `${fileCount} ${plural} with the current proposal.`,
        paneSub: "Undo an update",
        lead: "The Architect starts with the version before the undone update on conflicting lines. You’ll review the new proposal before agreeing.",
        footerHelp: "Stop keeps the current proposal. Need both changes? Use Request a change on the new proposal.",
        incomingLabel: "Before undone update",
        incomingAbsent: "This file wasn’t present before the undone update.",
        replacedNote: "Both sides added this file; the starting copy replaces it with the version before the undone update.",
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

/** detailVersion reads the requested version field from a loaded file detail. */
function detailVersion(detail: DesignOverlapDetail, version: OverlapVersionKey): FileText {
  switch (version) {
    case "starting_result": return detail.starting_result;
    case "current": return detail.current;
    case "incoming": return detail.incoming;
    case "base": return detail.base;
  }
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
  onResolve: (updateID: string, requestRevision: string, resolution: ConflictChoice) => void;
  onRefresh?: () => Promise<boolean> | void;
  onOpenHistory?: () => void;
}): OverlapReviewPresentation | null {
  const versionSelectID = useId();
  const attention = designUpdateConflictAttention(update);
  const updateID = update?.update_id ?? "";
  const revision = attention?.request_revision ?? "";
  const files = attention?.kind === "conflict" ? attention.files : [];

  const [selectedPath, setSelectedPath] = useState<string>("");
  const [viewSelection, setViewSelection] = useState<{ fileKey: string; view: OverlapViewID }>({ fileKey: "", view: "diff" });
  const [detailAttempt, setDetailAttempt] = useState(0);
  const [pageAttempt, setPageAttempt] = useState(0);
  const [detailState, setDetailState] = useState<OverlapDetailState>({ kind: "idle" });
  const [pagedState, setPagedState] = useState<PagedTextState | null>(null);
  const [showSavedDoc, setShowSavedDoc] = useState(false);
  const pageAbortRef = useRef<AbortController | null>(null);

  const activePath = attention?.kind === "conflict"
    ? (files.some((file) => file.path === selectedPath) ? selectedPath : (files[0]?.path ?? ""))
    : "";
  const activeFileKey = activePath === "" ? "" : `${updateID}:${revision}:${activePath}`;
  const activeView: OverlapViewID = viewSelection.fileKey === activeFileKey ? viewSelection.view : "diff";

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

  const activeFile = files.find((file) => file.path === activePath);
  const matchesCurrent = detailState.kind !== "idle" &&
    detailState.updateID === updateID && detailState.revision === revision && detailState.path === activePath;
  const activeDetail = matchesCurrent && detailState.kind === "ready" ? detailState.detail : undefined;
  const loadingCurrent = attention?.kind === "conflict" && request !== undefined && activePath !== "" &&
    (!matchesCurrent || detailState.kind === "loading");
  const failedCurrent = matchesCurrent && detailState.kind === "failed" ? detailState : undefined;

  const activeVersionKey: OverlapVersionKey | null = isOverlapVersionKey(activeView) ? activeView : null;
  const activeVersionInitial = activeDetail !== undefined && activeVersionKey !== null
    ? detailVersion(activeDetail, activeVersionKey) : undefined;
  const needsPagedText = activeVersionInitial !== undefined &&
    activeVersionInitial.content.type === "omitted" && activeVersionInitial.content.value === "too_large";
  const activePagedKey = activeVersionKey === null || activeFileKey === "" ? "" : `${activeFileKey}:${activeVersionKey}`;

  // Load page 1 automatically when the chosen version was omitted as too large;
  // abort any in-flight page or Load more request on version/file/revision change or unmount.
  useEffect(() => {
    pageAbortRef.current?.abort();
    pageAbortRef.current = null;
    if (!needsPagedText || request === undefined || activeVersionKey === null || attention?.kind !== "conflict") return;
    const controller = new AbortController();
    pageAbortRef.current = controller;
    setPagedState({
      key: activePagedKey, text: "", contentType: "pending", loading: true, error: null, recovery: "none",
    });
    void request("get_design_update_conflict_text", {
      change_id: changeID,
      update_id: updateID,
      request_revision: revision,
      path: activePath,
      version: activeVersionKey,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (!result.ok) {
        const stale = result.status === 409 || result.body?.name === "conflict" ||
          result.status === 404 || result.body?.name === "not_found";
        if (stale) void onRefresh?.();
        const recovery = stale ? "reopen"
          : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
        setPagedState({
          key: activePagedKey, text: "", contentType: "pending", loading: false, error: result.message, recovery,
        });
        return;
      }
      const { content, next_cursor: nextCursor } = result.result;
      if (content.content.type === "text") {
        setPagedState({
          key: activePagedKey, text: content.content.value, contentType: "text", nextCursor,
          loading: false, error: null, recovery: "none",
        });
      } else if (content.content.type === "absent") {
        setPagedState({
          key: activePagedKey, text: "", contentType: "absent", loading: false, error: null, recovery: "none",
        });
      } else {
        setPagedState({
          key: activePagedKey, text: "", contentType: "omitted", omittedReason: content.content.value,
          loading: false, error: null, recovery: "none",
        });
      }
    });
    return () => {
      controller.abort();
      if (pageAbortRef.current === controller) pageAbortRef.current = null;
    };
  }, [needsPagedText, request, changeID, updateID, revision, attention?.kind, activePath, activeVersionKey, activePagedKey, pageAttempt, onRefresh]);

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
            onClick={() => onResolve(updateID, revision, "stop")}
          >
            {copy.stopLabel}
          </WorkspaceWriteButton>
        </div>
        <p className="overlap-foot-help">Stop keeps the current proposal.</p>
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
  const pagedLoadingInitial = needsPagedText && request !== undefined &&
    (currentPaged === null || (currentPaged.loading && currentPaged.contentType === "pending"));
  const pagedFailed = needsPagedText && currentPaged !== null && currentPaged.error !== null;

  async function loadNextPage() {
    if (request === undefined || activeVersionKey === null || currentPaged === null ||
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
      version: activeVersionKey,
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
      loading: false,
      error: null,
      recovery: "none",
    });
  }

  const proceedHeldReason = loadingCurrent || pagedLoadingInitial
    ? "Wait for the selected file comparison to finish loading, or stop to keep the current proposal."
    : failedCurrent !== undefined || pagedFailed
      ? "Retry or inspect an available comparison before proceeding, or stop to keep the current proposal."
      : null;

  const entries: FileReviewEntry[] = files.map((file) => ({
    key: file.path,
    name: file.path,
    status: STARTING_RESULT_LABEL[file.starting_result],
  }));
  const effectNote = activeFile === undefined ? null : startingResultNote(activeFile.starting_result, copy);
  const scrollableList = files.length > 4;

  const viewOptions: readonly SelectOption[] = [
    { value: "diff", label: "Changes from current proposal" },
    { value: "starting_result", label: "Starting file" },
    { value: "current", label: "Current proposal" },
    { value: "incoming", label: copy.incomingLabel },
    { value: "base", label: "Common base" },
  ];

  function renderVersionContent(versionKey: OverlapVersionKey, name: string, initial: FileText, absent: string) {
    if (initial.content.type !== "omitted" || initial.content.value !== "too_large") {
      return <FileVersion name={name} version={initial} absent={absent} />;
    }
    if (request === undefined) {
      return <p>Open this overlap in Highbay to inspect the full text in pages.</p>;
    }
    const state = activeVersionKey === versionKey ? currentPaged : null;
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
          <div className="overlap-paging">
            {state.nextCursor === undefined ? (
              <p role="status">End of file.</p>
            ) : (
              <>
                <Button variant="secondary" busy={state.loading} onClick={() => void loadNextPage()}>
                  {state.loading ? "Loading…" : "Load more"}
                </Button>
                <p role="status">More of this file remains.</p>
              </>
            )}
          </div>
        )}
      </div>
    );
  }

  function renderEvidence(detail: DesignOverlapDetail) {
    switch (activeView) {
      case "diff":
        if (detail.patch.content.type === "omitted" && detail.patch.content.value === "too_large") {
          return (
            <p>
              This diff is too large to display at once. Choose <strong>Starting file</strong>,{" "}
              <strong>Current proposal</strong>, or <strong>{copy.incomingLabel}</strong> above to inspect the full text in pages.
            </p>
          );
        }
        if (detail.patch.content.type === "unchanged") {
          return <p>The starting file matches the current proposal.</p>;
        }
        return <FileComparison label={`Changes from current proposal: ${detail.path}`} patch={detail.patch} hideHeading />;
      case "starting_result":
        return renderVersionContent(
          "starting_result",
          `Starting file: ${detail.path}`,
          detail.starting_result,
          "This file will be deleted from the starting copy.",
        );
      case "current":
        return renderVersionContent(
          "current",
          `Current proposal: ${detail.path}`,
          detail.current,
          "This file isn’t in the current proposal.",
        );
      case "incoming":
        return renderVersionContent(
          "incoming",
          `${copy.incomingLabel}: ${detail.path}`,
          detail.incoming,
          copy.incomingAbsent,
        );
      case "base":
        return renderVersionContent(
          "base",
          `Common base: ${detail.path}`,
          detail.base,
          "This file wasn’t in the common base.",
        );
    }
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
                if (next === "diff" || isOverlapVersionKey(next)) {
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
          onClick={() => onResolve(updateID, revision, "proceed")}
        >
          {copy.proceedLabel}
        </WorkspaceWriteButton>
        <WorkspaceWriteButton
          variant="ghost"
          availability={availability}
          disabled={actionBusy}
          onClick={() => onResolve(updateID, revision, "stop")}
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
        {settled.outcome === "saved"
          ? "Your choice was saved, but History couldn’t refresh yet."
          : "This overlap review is no longer open, and History couldn’t refresh yet."}
      </p>
      {onRefresh === undefined ? null : (
        <div className="request-actions">
          <Button variant="secondary" availability={availability} busy={refreshing} onClick={() => void onRefresh()}>
            Refresh History
          </Button>
        </div>
      )}
    </>
  );
}
