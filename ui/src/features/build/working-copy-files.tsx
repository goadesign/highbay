// The working-copy review opens the current file list beside Build and can
// show one file's current text and its two Git comparisons in the same pane.
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import type {
  WorkingCopyFile, WorkingCopyFileDetail, WorkingCopyFiles, WorkingCopyPatch,
} from "../../types";
import { Button, DetailPane, LinkButton, SourceCode, TextInput, patchLines } from "../../ui";
import { displayFilePath, filePathGroups } from "../../domain/file-paths";
import type { Failure } from "../../transport";
import type { WorkingCopySelection } from "../../workspace-adoption-controller";
import type { WorkspaceRequest } from "../../workspace-route";

interface WorkingCopyFilesPaneProps {
  review: WorkingCopySelection;
  request: WorkspaceRequest;
  onClose: () => void;
}

// copyStatus names the two status columns without exposing Git's one-character syntax.
const copyStatus: Record<WorkingCopyFile["index_status"], string> = {
  " ": "", M: "Modified", T: "Type changed", A: "Added", D: "Deleted", U: "Unresolved", "?": "Untracked",
};

// omissionMessage explains an unavailable current text or comparison.
const omissionMessage: Record<Extract<WorkingCopyFileDetail["current"], { type: "omitted" }>["value"], string> = {
  non_regular: "Highbay can show text from regular files only.",
  non_text: "This change has no text that Highbay can show here.",
  too_large: "This file is too large to show here.",
  conflict: "The index has unresolved entries for this file.",
  metadata_only: "The file’s metadata changed. Its text is unchanged.",
};

// WorkingCopyFilesPane reads the live list and keeps its search, pages and
// focused row while the owner opens a file from that listing.
export function WorkingCopyFilesPane({ review, request, onClose }: WorkingCopyFilesPaneProps) {
  const [search, setSearch] = useState("");
  const [query, setQuery] = useState("");
  const [page, setPage] = useState<WorkingCopyFiles>();
  const [selection, setSelection] = useState<string>();
  const [missingPath, setMissingPath] = useState<string>();
  const [file, setFile] = useState<WorkingCopyFileDetail>();
  const [busy, setBusy] = useState(true);
  const [failure, setFailure] = useState<Failure>();
  const requestRef = useRef<AbortController | null>(null);
  const opener = useRef<HTMLButtonElement | HTMLInputElement | null>(null);
  const searchInput = useRef<HTMLInputElement | null>(null);
  const body = useRef<HTMLDivElement | null>(null);
  const back = useRef<HTMLButtonElement | null>(null);
  const retry = useRef<HTMLButtonElement | null>(null);
  const focusAfterRetry = useRef(false);
  const listScrollTop = useRef(0);
  const failureName = failure?.body?.name;
  const copyMissing = failureName === "working_folder_missing";
  const reviewClosed = failureName === "not_found" || failureName === "target_changed";
  const listUnavailable = copyMissing || reviewClosed;
  const showingFile = selection !== undefined && !listUnavailable;
  const stale = failureName === "working_copy_file_missing" || failure?.status === 403 || failure?.status === 409;
  const canRetry = copyMissing || failure !== undefined && selection === undefined && !reviewClosed;

  const beginRead = useCallback(() => {
    requestRef.current?.abort();
    const controller = new AbortController();
    requestRef.current = controller;
    setBusy(true);
    return controller.signal;
  }, []);

  const openFile = useCallback(async (
    label: string,
    key: WorkingCopyFile["key"],
    revision: WorkingCopyFiles["revision"],
    trigger: HTMLButtonElement | HTMLInputElement | null,
  ) => {
    opener.current = trigger;
    listScrollTop.current = body.current?.scrollTop ?? 0;
    const signal = beginRead();
    setFile(undefined);
    setSelection(label);
    const outcome = await request("get_build_working_copy_file", {
      target_id: review.target_id, review_id: review.review_id, revision, file: key,
    }, signal);
    if (signal.aborted) return;
    setBusy(false);
    if (outcome.ok) {
      setFailure(undefined);
      setFile(outcome.result);
    } else {
      setFailure(outcome);
    }
  }, [beginRead, request, review.target_id, review.review_id]);

  const loadPage = useCallback(async (searchText: string, cursor?: string, lastCheckPath?: string) => {
    const signal = beginRead();
    if (cursor === undefined) {
      setPage(undefined);
      setMissingPath(undefined);
    }
    const outcome = await request("list_build_working_copy_files", {
      target_id: review.target_id, review_id: review.review_id, query: searchText, cursor,
    }, signal);
    if (signal.aborted) return;
    setBusy(false);
    if (!outcome.ok) {
      setFailure(outcome);
      return;
    }
    setFailure(undefined);
    setPage((previous) => cursor === undefined || previous === undefined ? outcome.result : {
      ...outcome.result, files: [...previous.files, ...outcome.result.files],
    });
    if (lastCheckPath !== undefined) {
      const match = outcome.result.last_check_matches.find((item) => item.name === lastCheckPath);
      if (match === undefined) setMissingPath(lastCheckPath);
      else void openFile(displayFilePath(match.name), match.key, outcome.result.revision, searchInput.current);
    }
  }, [beginRead, openFile, request, review.target_id, review.review_id]);

  useEffect(() => {
    // A person can reopen the same last-check link from the Build page.
    opener.current = null;
    setSelection(undefined);
    setFile(undefined);
    setSearch("");
    setQuery("");
    void loadPage("", undefined, review.lastCheckPath);
    return () => requestRef.current?.abort();
  }, [loadPage, review]);

  useLayoutEffect(() => {
    if (selection !== undefined) {
      back.current?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = 0;
    } else if (opener.current !== null) {
      const rowAvailable = opener.current.isConnected && !opener.current.disabled;
      const nextFocus = rowAvailable ? opener.current : searchInput.current;
      nextFocus?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = rowAvailable ? listScrollTop.current : 0;
      opener.current = null;
    }
  }, [selection]);

  useLayoutEffect(() => {
    if (busy || !focusAfterRetry.current) return;
    focusAfterRetry.current = false;
    if (document.activeElement === document.body) (retry.current ?? searchInput.current)?.focus({ preventScroll: true });
  }, [busy, canRetry]);

  function backToFiles(reopen: boolean) {
    setSelection(undefined);
    setFile(undefined);
    if (reopen) {
      void loadPage(query);
      return;
    }
    requestRef.current?.abort();
    setBusy(false);
    setFailure(undefined);
  }

  return (
    <DetailPane place="side" title="Working copy files" returnTo={showingFile ? "files" : "Build"}
      bodyRef={body} back={showingFile ? { onClick: () => backToFiles(stale), ref: back } : undefined}
      onClose={onClose}>
      <div hidden={selection !== undefined || listUnavailable}>
        {missingPath === undefined ? null : (
          <p className="build-copy-missing-match" role="status">No exact match for <code>{displayFilePath(missingPath)}</code> in the current changes.</p>
        )}
        <form className="build-copy-search" onSubmit={(event) => {
          event.preventDefault();
          setQuery(search);
          void loadPage(search);
        }}>
          <TextInput ref={searchInput} aria-label="Search current files" placeholder="Find a file" maxLength={512}
            value={search} onChange={(event) => setSearch(event.target.value)} />
          <Button type="submit" variant="secondary">Search</Button>
        </form>
        {page === undefined ? null : page.files.length === 0 ? <p>No current files match this search.</p> : (
          <ul className="build-copy-file-list" aria-label="Current affected files">
            {Array.from(filePathGroups(page.files, (item) => item.name)).flatMap(([directory, siblings]) => {
              const grouped = directory !== "" && siblings.length > 1;
              return [
                grouped ? (
                  <li key={`directory:${directory}`} className="build-copy-directory" aria-hidden="true"><code>{directory}</code></li>
                ) : null,
                ...siblings.map((item) => (
                  <li key={item.key} className="build-copy-file-row">
                    <LinkButton variant="text" aria-label={`Open ${item.name}`} disabled={busy || stale}
                      onClick={(event) => void openFile(item.name, item.key, page.revision, event.currentTarget)}>
                      <code>{grouped ? item.name.slice(directory.length) : item.name}</code>
                    </LinkButton>
                    <span>{workingCopyStatus(item)}</span>
                  </li>
                )),
              ];
            })}
          </ul>
        )}
        {page?.next_cursor === undefined || stale ? null : (
          <Button variant="secondary" disabled={busy} onClick={() => void loadPage(query, page.next_cursor)}>
            Load more files
          </Button>
        )}
      </div>
      {!showingFile ? null : (
        <section className="build-copy-file-detail">
          <h3><code>{selection}</code></h3>
          {file === undefined ? null : <WorkingCopyFileRead file={file} />}
        </section>
      )}
      {busy ? <p role="status">{selection === undefined ? "Reading current files…" : "Reading this file…"}</p> : null}
      {failure === undefined || busy ? null : <p role="status">{failure.message}</p>}
      {canRetry ? (
        <Button ref={retry} variant="secondary" aria-disabled={busy || undefined} onClick={(event) => {
          if (busy) return;
          focusAfterRetry.current = document.activeElement === event.currentTarget;
          backToFiles(true);
        }}>{copyMissing ? "Check files again" : "Reopen current list"}</Button>
      ) : null}
    </DetailPane>
  );
}

// workingCopyStatus keeps staged and unstaged changes distinguishable in a path list.
function workingCopyStatus(file: WorkingCopyFile): string {
  if (file.index_status === "?") return "Untracked";
  if (file.index_status === "M" && file.worktree_status === "M") return "Staged and unstaged changes";
  return [
    file.index_status === " " ? "" : `${copyStatus[file.index_status]} in staging`,
    file.worktree_status === " " ? "" : `${copyStatus[file.worktree_status]} in the working copy`,
  ].filter((status) => status !== "").join(" · ");
}

// WorkingCopyFileRead labels the live file and each separate comparison.
function WorkingCopyFileRead({ file }: { file: WorkingCopyFileDetail }) {
  return (
    <>
      <section>
        <h4>Current file in this working copy</h4>
        {file.current.type === "text" ? <CopySource name={file.file.name} text={file.current.value} />
          : <p>{file.current.type === "absent" ? "The working file is absent." : omissionMessage[file.current.value]}</p>}
      </section>
      <WorkingCopyComparison label="Staged changes" patch={file.staged} />
      <WorkingCopyComparison label="Unstaged changes" patch={file.unstaged} />
    </>
  );
}

// WorkingCopyComparison shows meaningful file changes or its exact omission reason.
function WorkingCopyComparison({ label, patch }: { label: string; patch: WorkingCopyPatch }) {
  if (patch.content.type === "unchanged") return null;
  return (
    <section>
      <h4>{label}</h4>
      {patch.content.type === "patch" ? <SourceCode label={label} {...patchLines(patch.content.value)} />
        : <p>{omissionMessage[patch.content.value]}</p>}
    </section>
  );
}

// CopySource keeps the current text and final newline when the owner copies it.
function CopySource({ name, text }: { name: string; text: string }) {
  const finalNewline = text.endsWith("\n");
  const lines = text.split("\n");
  if (finalNewline) lines.pop();
  const source = lines.map((line, index) => ({ text: line, number: index + 1 }));
  return <SourceCode label={name} lines={source} finalNewline={finalNewline} />;
}
