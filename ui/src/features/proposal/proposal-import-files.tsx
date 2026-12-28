// ProposalImportFilesPane lists committed files whose imports newly conflict
// with a proposal's service boundaries and opens highlighted file excerpts in
// one non-modal side pane while preserving focus across reconnects.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  Button, DetailPane, FileReviewPager, FileReviewRows, LinkButton, ServiceImportSource, type FileReviewEntry,
} from "../../ui";
import { displayFilePath } from "../../domain/file-paths";
import type { ProposalImportFile, ProposalImportFiles } from "../../types";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";

const IMPORT_PAGE_SIZE = 15;

export interface ProposalImportFilesPaneProps {
  changeID: string;
  revision: string;
  expectedCommit: string;
  availability: WorkspaceActionAvailability;
  opener?: HTMLButtonElement;
  request: WorkspaceRequest;
  onClose: () => void;
}

// ProposalImportFilesPane reads affected committed files on demand and keeps
// pagination, selection, and focus stable across workspace reconnects.
export function ProposalImportFilesPane({
  changeID, revision, expectedCommit, availability, opener, request, onClose,
}: ProposalImportFilesPaneProps) {
  const [offset, setOffset] = useState(0);
  const [listAttempt, setListAttempt] = useState(0);
  const [listState, setListState] = useState<{
    page?: ProposalImportFiles; loading: boolean; error?: string;
  }>({ loading: true });
  const [selectedPath, setSelectedPath] = useState<string>();
  const [fileAttempt, setFileAttempt] = useState(0);
  const [fileState, setFileState] = useState<{
    value?: ProposalImportFile; loading: boolean; error?: string;
  }>({ loading: false });
  const body = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const rowRef = useRef<HTMLButtonElement | null>(null);
  const listScrollTop = useRef(0);

  useEffect(() => {
    const controller = new AbortController();
    setListState((prev) => ({ page: prev.page, loading: true, error: undefined }));
    void request("list_proposal_import_files", {
      change_id: changeID,
      request_revision: revision,
      expected_commit: expectedCommit,
      offset,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) setListState({ page: result.result, loading: false });
      else setListState((prev) => ({ page: prev.page, loading: false, error: result.message }));
    });
    return () => controller.abort();
  }, [changeID, revision, expectedCommit, offset, listAttempt, request]);

  useEffect(() => {
    if (selectedPath === undefined) return;
    const controller = new AbortController();
    setFileState({ loading: true });
    void request("get_proposal_import_file", {
      change_id: changeID,
      request_revision: revision,
      expected_commit: expectedCommit,
      path: selectedPath,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) setFileState({ value: result.result, loading: false });
      else setFileState({ loading: false, error: result.message });
    });
    return () => controller.abort();
  }, [changeID, revision, expectedCommit, selectedPath, fileAttempt, request]);

  useLayoutEffect(() => {
    if (body.current === null) return;
    if (selectedPath !== undefined) {
      body.current.scrollTop = 0;
      back.current?.focus({ preventScroll: true });
    } else if (rowRef.current !== null && rowRef.current.isConnected) {
      body.current.scrollTop = listScrollTop.current;
      rowRef.current.focus({ preventScroll: true });
      rowRef.current = null;
    }
  }, [selectedPath]);

  const page = listState.page;
  const entries: FileReviewEntry[] = (page?.files ?? []).map((item) => ({
    key: item.path,
    name: item.path,
  }));
  const hasPrevious = page !== undefined && page.offset > 0;
  const hasNext = page !== undefined && page.offset + page.files.length < page.total;

  return (
    <DetailPane place="side" title={selectedPath === undefined ? "Affected files" : displayFilePath(selectedPath)}
      returnTo={selectedPath === undefined ? "the proposal" : "affected files"}
      returnFocusTo={opener} bodyRef={body} sourcePositionKey={selectedPath} onClose={onClose}
      back={selectedPath === undefined ? undefined : { ref: back, onClick: () => setSelectedPath(undefined) }}>
      <div className="file-review-list" hidden={selectedPath !== undefined} aria-busy={listState.loading}>
        {listState.loading && page === undefined ? <p role="status">Loading affected files…</p> : null}
        {listState.error === undefined ? null : (
          <>
            <p className="workspace-error" role="alert">{listState.error}</p>
            <Button variant="secondary" availability={availability}
              onClick={() => setListAttempt((n) => n + 1)}>
              Try again
            </Button>
          </>
        )}
        {page === undefined ? null : page.total === 0 ? (
          <p role="status">No affected files found.</p>
        ) : (
          <>
            <FileReviewPager offset={page.offset} shown={page.files.length} total={page.total} unit="file"
              navigation={!hasPrevious && !hasNext ? undefined : {
                busy: listState.loading,
                availability,
                onPrevious: hasPrevious ? () => setOffset(Math.max(0, page.offset - IMPORT_PAGE_SIZE)) : undefined,
                onNext: hasNext ? () => setOffset(page.offset + IMPORT_PAGE_SIZE) : undefined,
              }} />
            <FileReviewRows label="Affected files" files={entries} disabled={listState.loading}
              availability={availability} onOpen={(filePath, button) => {
                rowRef.current = button;
                listScrollTop.current = body.current?.scrollTop ?? 0;
                setSelectedPath(filePath);
              }} />
          </>
        )}
      </div>
      {selectedPath === undefined ? null : (
        <div className="service-import-detail" aria-busy={fileState.loading}>
          {fileState.loading ? <p role="status">Loading file…</p> : null}
          {fileState.error === undefined ? null : (
            <>
              <p className="workspace-error" role="alert">{fileState.error}</p>
              <LinkButton variant="text" availability={availability}
                onClick={() => setFileAttempt((n) => n + 1)}>
                Try again
              </LinkButton>
            </>
          )}
          {fileState.value === undefined ? null : (
            <ServiceImportSource file={{ ...fileState.value, commit: expectedCommit }} />
          )}
        </div>
      )}
    </DetailPane>
  );
}
