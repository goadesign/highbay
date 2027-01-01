// Complete overlap review for a Design update whose changes intersect with the
// current proposal: puts the overlapping file list and current-to-starting
// comparison first, pages large valid UTF-8 text on demand, and binds proceed
// and stop actions to the reviewed proposal revision.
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

type OverlapDetailState =
  | { kind: "idle" }
  | { kind: "loading"; updateID: string; revision: string; path: string }
  | { kind: "ready"; updateID: string; revision: string; path: string; detail: DesignOverlapDetail }
  | { kind: "failed"; updateID: string; revision: string; path: string; message: string; recovery: "reopen" | "retry" | "none" };

interface PagedTextState {
  text: string;
  contentType: "pending" | "text" | "absent" | "omitted";
  omittedReason?: Extract<FileText["content"], { type: "omitted" }>["value"];
  totalBytes: number;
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
  wholeFileNote: string;
  proceedLabel: string;
  stopLabel: string;
}

const STARTING_RESULT_LABEL: Record<DesignOverlapFile["starting_result"], string> = {
  file: "Updated file",
  empty_file: "Leaves empty file",
  replaced_file: "Replaces whole file",
  restored_file: "Restores deleted file",
  restored_empty_file: "Restores empty file",
  deleted: "Deleted",
};

/** utf8ByteLength counts UTF-8 bytes without requiring a global TextEncoder in VM test sandboxes. */
function utf8ByteLength(text: string): number {
  if (typeof TextEncoder !== "undefined") return new TextEncoder().encode(text).length;
  let bytes = 0;
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      bytes += 4;
      i += 1;
    } else bytes += 3;
  }
  return bytes;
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
        wholeFileNote: "Both sides added this file; the starting copy replaces it with the project’s file.",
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
        wholeFileNote: "Both sides added this file; the starting copy replaces it with your saved edit.",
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
        wholeFileNote: "Both sides added this file; the starting copy replaces it with the version before the undone update.",
        proceedLabel: fileCount === 1 ? "Continue undo" : `Continue undo (${fileCount} files)`,
        stopLabel: "Stop undo",
      };
  }
}

/** isWholeFileReplacement reports an add/add overlap where the starting file replaces the current proposal's file. */
function isWholeFileReplacement(detail: DesignOverlapDetail): boolean {
  return detail.base.content.type === "absent" &&
    detail.current.content.type !== "absent" &&
    detail.starting_result.content.type !== "absent";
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
  const [attempt, setAttempt] = useState(0);
  const [detailState, setDetailState] = useState<OverlapDetailState>({ kind: "idle" });

  const activePath = files.some((file) => file.path === selectedPath) ? selectedPath : (files[0]?.path ?? "");

  // Fetch the bounded comparison for the selected overlapping path on demand;
  // abort any in-flight read when switching files or when the revision moves.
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
  }, [request, changeID, updateID, revision, activePath, attempt, onRefresh]);

  const activeFile = files.find((file) => file.path === activePath);
  const matchesCurrent = detailState.kind !== "idle" &&
    detailState.updateID === updateID && detailState.revision === revision && detailState.path === activePath;
  const activeDetail = matchesCurrent && detailState.kind === "ready" ? detailState.detail : undefined;
  const loadingCurrent = request !== undefined && activePath !== "" && (!matchesCurrent || detailState.kind === "loading");
  const failedCurrent = matchesCurrent && detailState.kind === "failed" ? detailState : undefined;
  const entries: FileReviewEntry[] = files.map((file) => ({
    key: file.path,
    name: file.path,
    status: STARTING_RESULT_LABEL[file.starting_result],
    detail: file.path === activePath ? "Open below" : undefined,
  }));

  return (
    <section className="request-comparison" aria-label="Overlapping files review">
      <p className="overlap-heading"><strong>{copy.heading}</strong></p>
      <p>{copy.lead}</p>
      <FileReviewRows
        label="Overlapping files"
        files={entries}
        availability={availability}
        onOpen={(key) => setSelectedPath(key)}
      />
      {activePath === "" ? null : (
        <div className="overlap-file-panel">
          <p className="overlap-file-head">
            <strong>File:</strong> <code>{activePath}</code>
          </p>
          {activeFile?.starting_result === "replaced_file" ||
            (activeDetail !== undefined && isWholeFileReplacement(activeDetail)) ? (
            <p className="overlap-consequence">{copy.wholeFileNote}</p>
          ) : null}
          {loadingCurrent ? (
            <p role="status">Loading comparison…</p>
          ) : failedCurrent !== undefined ? (
            <div className="overlap-error">
              <p role="alert">{failedCurrent.message}</p>
              {failedCurrent.recovery === "retry" ? (
                <LinkButton variant="text" onClick={() => setAttempt((count) => count + 1)}>Try again</LinkButton>
              ) : null}
            </div>
          ) : activeDetail !== undefined ? (
            <OverlapFileTabs
              key={`${updateID}:${revision}:${activePath}`}
              changeID={changeID}
              updateID={updateID}
              revision={revision}
              detail={activeDetail}
              copy={copy}
              request={request}
              onRefresh={onRefresh}
            />
          ) : null}
        </div>
      )}
      <div className="request-actions">
        <WorkspaceWriteButton
          variant="secondary"
          availability={availability}
          disabled={actionBusy}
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

/** OverlapFileTabs puts the change from the current proposal first, followed by full inspectable versions. */
function OverlapFileTabs({
  changeID, updateID, revision, detail, copy, request, onRefresh,
}: {
  changeID: string;
  updateID: string;
  revision: string;
  detail: DesignOverlapDetail;
  copy: OverlapCopy;
  request?: WorkspaceRequest;
  onRefresh?: () => Promise<boolean> | void;
}) {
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

  const tabs: [FileReviewTab, ...FileReviewTab[]] = [
    { id: "diff", label: "Changes from current proposal", content: diffContent },
    {
      id: "starting",
      label: "Starting file",
      content: <PagedOverlapVersion key={`${updateID}:${revision}:${detail.path}:starting_result`}
        changeID={changeID} updateID={updateID} revision={revision} path={detail.path}
        versionKey="starting_result" name={`Starting file: ${detail.path}`} initial={detail.starting_result}
        absent="This file will be deleted from the starting copy." request={request} onRefresh={onRefresh} />,
    },
    {
      id: "current",
      label: "Current proposal",
      content: <PagedOverlapVersion key={`${updateID}:${revision}:${detail.path}:current`}
        changeID={changeID} updateID={updateID} revision={revision} path={detail.path}
        versionKey="current" name={`Current proposal: ${detail.path}`} initial={detail.current}
        absent="This file isn’t in the current proposal." request={request} onRefresh={onRefresh} />,
    },
    {
      id: "incoming",
      label: copy.incomingTab,
      content: <PagedOverlapVersion key={`${updateID}:${revision}:${detail.path}:incoming`}
        changeID={changeID} updateID={updateID} revision={revision} path={detail.path}
        versionKey="incoming" name={`${copy.incomingTab}: ${detail.path}`} initial={detail.incoming}
        absent={copy.incomingAbsent} request={request} onRefresh={onRefresh} />,
    },
    {
      id: "base",
      label: "Common base",
      content: <PagedOverlapVersion key={`${updateID}:${revision}:${detail.path}:base`}
        changeID={changeID} updateID={updateID} revision={revision} path={detail.path}
        versionKey="base" name={`Common base: ${detail.path}`} initial={detail.base}
        absent="This file wasn’t in the common base." request={request} onRefresh={onRefresh} />,
    },
  ];
  return <FileReviewTabs tabs={tabs} />;
}

/** PagedOverlapVersion renders inline FileText directly and pages large UTF-8 text on demand. */
function PagedOverlapVersion({
  changeID, updateID, revision, path, versionKey, name, initial, absent, request, onRefresh,
}: {
  changeID: string;
  updateID: string;
  revision: string;
  path: string;
  versionKey: OverlapVersionKey;
  name: string;
  initial: FileText;
  absent: string;
  request?: WorkspaceRequest;
  onRefresh?: () => Promise<boolean> | void;
}) {
  const needsPaging = initial.content.type === "omitted" && initial.content.value === "too_large";
  const [paged, setPaged] = useState<PagedTextState>({
    text: "", contentType: "pending", totalBytes: 0, loading: needsPaging, error: null, recovery: "none",
  });
  const [retryTick, setRetryTick] = useState(0);
  const pageAbortRef = useRef<AbortController | null>(null);

  // Abort any in-flight Load more request when leaving this exact file version.
  useEffect(() => () => {
    pageAbortRef.current?.abort();
    pageAbortRef.current = null;
  }, [changeID, updateID, revision, path, versionKey]);

  // Load page 1 automatically when the inline file detail omitted a large valid text version.
  useEffect(() => {
    if (!needsPaging || request === undefined) return;
    pageAbortRef.current?.abort();
    const controller = new AbortController();
    pageAbortRef.current = controller;
    setPaged({ text: "", contentType: "pending", totalBytes: 0, loading: true, error: null, recovery: "none" });
    void request("get_design_update_conflict_text", {
      change_id: changeID, update_id: updateID, request_revision: revision, path, version: versionKey,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (!result.ok) {
        const stale = result.status === 409 || result.body?.name === "conflict" ||
          result.status === 404 || result.body?.name === "not_found";
        if (stale) void onRefresh?.();
        const recovery = stale ? "reopen"
          : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
        setPaged((prev) => ({ ...prev, loading: false, error: result.message, recovery }));
        return;
      }
      const { content, total_bytes: totalBytes, next_cursor: nextCursor } = result.result;
      if (content.content.type === "text") {
        setPaged({
          text: content.content.value, contentType: "text", totalBytes, nextCursor,
          loading: false, error: null, recovery: "none",
        });
      } else if (content.content.type === "absent") {
        setPaged({ text: "", contentType: "absent", totalBytes: 0, loading: false, error: null, recovery: "none" });
      } else {
        setPaged({
          text: "", contentType: "omitted", omittedReason: content.content.value, totalBytes,
          loading: false, error: null, recovery: "none",
        });
      }
    });
    return () => controller.abort();
  }, [needsPaging, request, changeID, updateID, revision, path, versionKey, retryTick, onRefresh]);

  if (!needsPaging) {
    return <FileVersion name={name} version={initial} absent={absent} />;
  }
  if (request === undefined) {
    return <p>Open this overlap in Highbay to inspect the full text in pages.</p>;
  }

  async function loadNextPage() {
    if (request === undefined || paged.loading || paged.nextCursor === undefined) return;
    const cursor = paged.nextCursor;
    pageAbortRef.current?.abort();
    const controller = new AbortController();
    pageAbortRef.current = controller;
    setPaged((prev) => ({ ...prev, loading: true, error: null, recovery: "none" }));
    const result = await request("get_design_update_conflict_text", {
      change_id: changeID, update_id: updateID, request_revision: revision, path, version: versionKey, cursor,
    }, controller.signal);
    if (controller.signal.aborted) return;
    if (!result.ok) {
      const stale = result.status === 409 || result.body?.name === "conflict" ||
        result.status === 404 || result.body?.name === "not_found";
      if (stale) void onRefresh?.();
      const recovery = stale ? "reopen"
        : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
      setPaged((prev) => ({ ...prev, loading: false, error: result.message, recovery }));
      return;
    }
    const { content, total_bytes: totalBytes, next_cursor: nextCursor } = result.result;
    setPaged((prev) => ({
      ...prev,
      text: content.content.type === "text" ? prev.text + content.content.value : prev.text,
      contentType: content.content.type === "text" ? "text" : prev.contentType,
      totalBytes,
      nextCursor,
      loading: false,
      error: null,
      recovery: "none",
    }));
  }

  const loadedBytes = utf8ByteLength(paged.text);
  const renderedVersion: FileText | null = paged.contentType === "text"
    ? { content: { type: "text", value: paged.text } }
    : paged.contentType === "absent"
      ? { content: { type: "absent", value: {} } }
      : paged.contentType === "omitted" && paged.omittedReason !== undefined
        ? { content: { type: "omitted", value: paged.omittedReason } }
        : null;

  return (
    <div className="overlap-paged">
      {renderedVersion === null && paged.loading ? <p role="status">Loading file text…</p> : null}
      {renderedVersion === null ? null : <FileVersion name={name} version={renderedVersion} absent={absent} />}
      {paged.error === null ? null : (
        <div className="overlap-error">
          <p role="alert">{paged.error}</p>
          {paged.recovery === "retry" ? (
            <LinkButton variant="text" onClick={() => {
              if (paged.contentType === "pending") setRetryTick((count) => count + 1);
              else void loadNextPage();
            }}>Try again</LinkButton>
          ) : null}
        </div>
      )}
      {paged.contentType !== "text" ? null : (
        <div className="overlap-paging">
          <p role="status">
            Showing {loadedBytes.toLocaleString()} of {paged.totalBytes.toLocaleString()} bytes
          </p>
          {paged.nextCursor === undefined ? null : (
            <Button variant="secondary" busy={paged.loading} onClick={() => void loadNextPage()}>
              {paged.loading ? "Loading…" : "Load more"}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
