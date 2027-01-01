// Complete overlap review for a Design update whose changes intersect with the
// current proposal: owns both the per-file comparison read and any on-demand
// paged text read in one place, puts the overlapping file list and
// current-to-starting diff first, holds Proceed while the visible comparison
// or paged read is loading or unavailable, and binds Proceed and Stop to the
// reviewed proposal revision.
import React, { useEffect, useRef, useState } from "react";
import { shortCommit } from "../../domain/adoption";
import type {
  DesignOverlapDetail, DesignOverlapFile, DesignUpdate, FileText, Operations,
} from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";
import {
  Button, FileComparison, FileReviewRows, FileReviewTabs, FileVersion, LinkButton,
  WorkspaceWriteButton, type ActionAvailability, type FileReviewEntry, type FileReviewTab,
} from "../../ui";

type ConflictChoice = Operations["resolve_design_update"]["request"]["resolution"];
type OverlapAttention = Extract<
  Extract<DesignUpdate["status"], { state: "needs_attention" }>["attention"],
  { kind: "conflict" }
>;
type UnavailableOverlapAttention = Extract<
  Extract<DesignUpdate["status"], { state: "needs_attention" }>["attention"],
  { kind: "conflict_unavailable" }
>;
type OverlapVersionKey = Operations["get_design_update_conflict_text"]["request"]["version"];
type OverlapTabID = "diff" | OverlapVersionKey;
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
  heading: string;
  lead: string;
  needBoth: string;
  incomingTab: string;
  incomingAbsent: string;
  replacedNote: string;
  proceedLabel: string;
  stopLabel: string;
}

const STARTING_RESULT_LABEL: Record<StartingResultKind, string> = {
  file: "Updated file",
  empty_file: "Leaves empty file",
  replaced_file: "Replaces whole file",
  restored_file: "Restores deleted file",
  restored_empty_file: "Restores empty file",
  deleted: "Deleted",
};

const VERSION_TABS: ReadonlySet<string> = new Set<OverlapVersionKey>([
  "starting_result", "current", "incoming", "base",
]);

/** isOverlapVersionKey narrows a tab identifier to a bounded text version. */
function isOverlapVersionKey(value: string): value is OverlapVersionKey {
  return VERSION_TABS.has(value);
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

/** overlapCopy derives concise, evidence-first headings, tab labels, and verified actions from the update input. */
function overlapCopy(input: DesignUpdate["input"], fileCount: number): OverlapCopy {
  const plural = fileCount === 1 ? "file conflicts" : "files conflict";
  switch (input.kind) {
    case "project_refresh": {
      const commit = shortCommit(input.source.project_commit);
      return {
        heading: `${fileCount} ${plural} with the project`,
        lead: "The Architect will start with the project’s version of conflicting lines. You’ll review the new proposal before agreeing.",
        needBoth: "Need both changes? Use Request a change on the new proposal, or stop here and coordinate in Project channel.",
        incomingTab: `Project commit ${commit}`,
        incomingAbsent: `This file isn’t in project commit ${commit}.`,
        replacedNote: "Both sides added this file; the starting copy replaces it with the project’s file.",
        proceedLabel: fileCount === 1 ? "Use this starting file" : `Use these ${fileCount} starting files`,
        stopLabel: "Stop refresh",
      };
    }
    case "document_edit":
      return {
        heading: `${fileCount} ${plural} with the current proposal`,
        lead: "The Architect will start with your saved edit on conflicting lines. You’ll review the new proposal before agreeing.",
        needBoth: "Need both changes? Use Request a change on the new proposal to combine wording from both.",
        incomingTab: "Your saved edit",
        incomingAbsent: "Your saved edit removes this file.",
        replacedNote: "Both sides added this file; the starting copy replaces it with your saved edit.",
        proceedLabel: "Apply merged file",
        stopLabel: "Stop edit",
      };
    default:
      return {
        heading: `${fileCount} ${plural} with the current proposal`,
        lead: "The Architect will start with the version before the undone update on conflicting lines. You’ll review the new proposal before agreeing.",
        needBoth: "Need both changes? Use Request a change on the new proposal to combine changes from both.",
        incomingTab: "Before undone update",
        incomingAbsent: "This file wasn’t present before the undone update.",
        replacedNote: "Both sides added this file; the starting copy replaces it with the version before the undone update.",
        proceedLabel: fileCount === 1 ? "Continue undo" : `Continue undo (${fileCount} files)`,
        stopLabel: "Stop undo",
      };
  }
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

/** DesignUpdateConflict renders the complete overlapping-file review and proceed/stop controls. */
export function DesignUpdateConflict({
  changeID, update, attention, request, availability, actionBusy, onResolve, onRefresh,
}: {
  changeID: string;
  update: DesignUpdate;
  attention: OverlapAttention;
  request?: WorkspaceRequest;
  availability?: ActionAvailability;
  actionBusy: boolean;
  onResolve: (updateID: string, requestRevision: string, resolution: ConflictChoice) => void;
  onRefresh?: () => Promise<boolean> | void;
}) {
  const { update_id: updateID, input } = update;
  const { request_revision: revision, files } = attention;
  const copy = overlapCopy(input, files.length);
  const [selectedPath, setSelectedPath] = useState<string>(() => files[0]?.path ?? "");
  const [tabSelection, setTabSelection] = useState<{ fileKey: string; tab: OverlapTabID }>({ fileKey: "", tab: "diff" });
  const [detailAttempt, setDetailAttempt] = useState(0);
  const [pageAttempt, setPageAttempt] = useState(0);
  const [detailState, setDetailState] = useState<OverlapDetailState>({ kind: "idle" });
  const [pagedState, setPagedState] = useState<PagedTextState | null>(null);
  const pageAbortRef = useRef<AbortController | null>(null);

  const activePath = files.some((file) => file.path === selectedPath) ? selectedPath : (files[0]?.path ?? "");
  const activeFileKey = `${updateID}:${revision}:${activePath}`;
  const activeTab: OverlapTabID = tabSelection.fileKey === activeFileKey ? tabSelection.tab : "diff";

  // Fetch the bounded comparison for the selected overlapping path on demand;
  // abort any in-flight read when switching files, changing revisions, or leaving History.
  useEffect(() => {
    if (request === undefined || activePath === "") {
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
  }, [request, changeID, updateID, revision, activePath, detailAttempt, onRefresh]);

  const activeFile = files.find((file) => file.path === activePath);
  const matchesCurrent = detailState.kind !== "idle" &&
    detailState.updateID === updateID && detailState.revision === revision && detailState.path === activePath;
  const activeDetail = matchesCurrent && detailState.kind === "ready" ? detailState.detail : undefined;
  const loadingCurrent = request !== undefined && activePath !== "" && (!matchesCurrent || detailState.kind === "loading");
  const failedCurrent = matchesCurrent && detailState.kind === "failed" ? detailState : undefined;

  const activeVersionKey: OverlapVersionKey | null = isOverlapVersionKey(activeTab) ? activeTab : null;
  const activeVersionInitial = activeDetail !== undefined && activeVersionKey !== null
    ? detailVersion(activeDetail, activeVersionKey) : undefined;
  const needsPagedText = activeVersionInitial !== undefined &&
    activeVersionInitial.content.type === "omitted" && activeVersionInitial.content.value === "too_large";
  const activePagedKey = activeVersionKey === null ? "" : `${activeFileKey}:${activeVersionKey}`;

  // Load page 1 automatically when the selected version tab was omitted as too large;
  // abort any in-flight page or Load more request on tab/file/revision change or unmount.
  useEffect(() => {
    pageAbortRef.current?.abort();
    pageAbortRef.current = null;
    if (!needsPagedText || request === undefined || activeVersionKey === null) return;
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
  }, [needsPagedText, request, changeID, updateID, revision, activePath, activeVersionKey, activePagedKey, pageAttempt, onRefresh]);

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
    ? "Wait for the selected file comparison to finish loading before proceeding, or stop to keep the current proposal."
    : failedCurrent !== undefined || pagedFailed
      ? "Retry or inspect an available file comparison before proceeding, or stop to keep the current proposal."
      : null;

  const entries: FileReviewEntry[] = files.map((file) => ({
    key: file.path,
    name: file.path,
    status: STARTING_RESULT_LABEL[file.starting_result],
    detail: file.path === activePath ? "Open below" : undefined,
  }));
  const effectNote = activeFile === undefined ? null : startingResultNote(activeFile.starting_result, copy);
  const scrollableList = files.length > 6;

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

  return (
    <section className="request-comparison" aria-label="Overlapping files review">
      <p className="overlap-heading"><strong>{copy.heading}</strong></p>
      <p>{copy.lead}</p>
      <div
        className="overlap-file-list"
        data-scrollable={scrollableList ? "true" : undefined}
        role={scrollableList ? "region" : undefined}
        aria-label={scrollableList ? "Overlapping files list" : undefined}
        tabIndex={scrollableList ? 0 : undefined}
      >
        <FileReviewRows
          label="Overlapping files"
          files={entries}
          availability={availability}
          onOpen={(key) => setSelectedPath(key)}
        />
      </div>
      {activePath === "" ? null : (
        <div className="overlap-file-panel">
          <p className="overlap-file-head">
            <strong>File:</strong> <code>{activePath}</code>
          </p>
          {effectNote === null ? null : <p className="overlap-consequence">{effectNote}</p>}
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
            <FileReviewTabs
              key={activeFileKey}
              selection={{
                value: activeTab,
                onChange: (next) => {
                  if (next === "diff" || isOverlapVersionKey(next)) {
                    setTabSelection({ fileKey: activeFileKey, tab: next });
                  }
                },
              }}
              tabs={buildOverlapTabs(activeDetail, copy, renderVersionContent)}
            />
          ) : null}
        </div>
      )}
      {proceedHeldReason === null ? null : <p className="overlap-consequence" role="status">{proceedHeldReason}</p>}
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
        <span className="overlap-consequence">Keeps the current proposal (Not applied).</span>
      </div>
      <p className="overlap-consequence">{copy.needBoth}</p>
    </section>
  );
}

/** buildOverlapTabs orders the change from the current proposal first, followed by full inspectable versions. */
function buildOverlapTabs(
  detail: DesignOverlapDetail,
  copy: OverlapCopy,
  renderVersion: (versionKey: OverlapVersionKey, name: string, initial: FileText, absent: string) => React.ReactNode,
): [FileReviewTab, ...FileReviewTab[]] {
  const diffContent = detail.patch.content.type === "omitted" && detail.patch.content.value === "too_large" ? (
    <p>
      This diff is too large to display at once. Open <strong>Starting file</strong>, <strong>Current proposal</strong>,
      or <strong>{copy.incomingTab}</strong> to inspect the full text in pages.
    </p>
  ) : detail.patch.content.type === "unchanged" ? (
    <p>The starting file matches the current proposal.</p>
  ) : (
    <FileComparison label={`Changes from current proposal: ${detail.path}`} patch={detail.patch} />
  );

  return [
    { id: "diff", label: "Changes from current proposal", content: diffContent },
    {
      id: "starting_result",
      label: "Starting file",
      content: renderVersion("starting_result", `Starting file: ${detail.path}`, detail.starting_result,
        "This file will be deleted from the starting copy."),
    },
    {
      id: "current",
      label: "Current proposal",
      content: renderVersion("current", `Current proposal: ${detail.path}`, detail.current,
        "This file isn’t in the current proposal."),
    },
    {
      id: "incoming",
      label: copy.incomingTab,
      content: renderVersion("incoming", `${copy.incomingTab}: ${detail.path}`, detail.incoming, copy.incomingAbsent),
    },
    {
      id: "base",
      label: "Common base",
      content: renderVersion("base", `Common base: ${detail.path}`, detail.base,
        "This file wasn’t in the common base."),
    },
  ];
}

/** DesignUpdateConflictUnavailable shows why an overlap cannot be approved and offers Stop only. */
export function DesignUpdateConflictUnavailable({
  update, attention, availability, actionBusy, onResolve,
}: {
  update: DesignUpdate;
  attention: UnavailableOverlapAttention;
  availability?: ActionAvailability;
  actionBusy: boolean;
  onResolve: (updateID: string, requestRevision: string, resolution: ConflictChoice) => void;
}) {
  const copy = overlapCopy(update.input, 1);
  return (
    <section className="request-comparison" aria-label="Overlap review unavailable">
      {attention.path === undefined ? null : (
        <p className="overlap-file-head"><strong>File:</strong> <code>{attention.path}</code></p>
      )}
      <p>{attention.reason}</p>
      <div className="request-actions">
        <WorkspaceWriteButton
          variant="secondary"
          availability={availability}
          disabled={actionBusy}
          onClick={() => onResolve(update.update_id, attention.request_revision, "stop")}
        >
          {copy.stopLabel}
        </WorkspaceWriteButton>
        <span className="overlap-consequence">Keeps the current proposal (Not applied).</span>
      </div>
    </section>
  );
}
