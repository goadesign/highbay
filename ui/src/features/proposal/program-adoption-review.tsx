// Before Agreement, show what the new service will change in an existing Go
// program. Browse opens that program's committed files in the proposal's one
// files pane: a page of the list, then one file in the same pane, then Back
// to the same page and row, and Close back to the proposal.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button, DetailPane, Ledger, LedgerRow, LinkButton, SourceCode } from "../../ui";
import { shortCommit } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { CheckedFileSource, ProposalCommandFiles } from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";

// FileRead holds the source read for the file on screen.
type FileRead = { kind: "loading" } | { kind: "failed"; message: string } | { kind: "ready"; value: CheckedFileSource };

// ListPage names one page of the list: the cursor that reads it, absent for
// the first page, and the place of its first file in the whole list.
type ListPage = { cursor?: string; start: number };

// ListRead is the page on screen and where it starts. It stays while the
// next page loads, and when that read fails.
type ListRead = { page?: ProposalCommandFiles; start: number; loading: boolean; error?: string };

// ProgramAdoptionReview keeps the plan separate from the existing files the
// Builder could change, and reads file names and source only while its pane
// is open. serviceKey names the proposal's service placement that adopts the
// program, so each read names the program it shows. The proposal owns which
// program's pane is open (active), so opening another program's files
// replaces the pane and Close never reveals an earlier one. A program that
// loses the pane keeps its page and file for when the person returns.
export function ProgramAdoptionReview({
  changeID, revision, serviceKey, serviceTitle, command, implementation, fileCount, active, onOpen, onClose, request,
}: {
  changeID: string;
  revision: string;
  serviceKey: string;
  serviceTitle: string;
  command: string;
  implementation: string;
  fileCount: number;
  active: boolean;
  onOpen: () => void;
  onClose: () => void;
  request: WorkspaceRequest;
}) {
  const [opener, setOpener] = useState<HTMLButtonElement>();
  const [pages, setPages] = useState<{ current: ListPage; earlier: readonly ListPage[] }>({
    current: { start: 0 }, earlier: [],
  });
  const [listAttempt, setListAttempt] = useState(0);
  const [list, setList] = useState<ListRead>({ start: 0, loading: true });
  const [selected, setSelected] = useState<string>();
  const [fileAttempt, setFileAttempt] = useState(0);
  const [file, setFile] = useState<FileRead>({ kind: "loading" });
  const openedFile = useRef<string | undefined>(undefined);
  const body = useRef<HTMLDivElement | null>(null);
  const back = useRef<HTMLButtonElement | null>(null);
  const listScrollTop = useRef(0);
  const open = active && opener !== undefined;
  const folder = command === "." ? "the root Go package" : command;

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    const { cursor, start } = pages.current;
    void request("list_proposal_command_files", {
      change_id: changeID, request_revision: revision, service_key: serviceKey, cursor,
    }, controller.signal).then((result) => {
      if (!controller.signal.aborted) setList((current) => result.ok
        ? { loading: false, page: result.result, start }
        : { ...current, loading: false, error: result.message });
    });
    return () => controller.abort();
  }, [request, changeID, revision, serviceKey, open, pages, listAttempt]);

  useEffect(() => {
    if (!open || selected === undefined) return;
    const controller = new AbortController();
    void request("get_proposal_command_file", {
      change_id: changeID, request_revision: revision, service_key: serviceKey, path: selected,
    }, controller.signal).then((result) => {
      if (!controller.signal.aborted) setFile(result.ok
        ? { kind: "ready", value: result.result } : { kind: "failed", message: result.message });
    });
    return () => controller.abort();
  }, [request, changeID, revision, serviceKey, open, selected, fileAttempt]);

  // Opening a file starts at its Back control and the top of the file.
  useLayoutEffect(() => {
    if (!open || selected === undefined) return;
    back.current?.focus({ preventScroll: true });
    if (body.current !== null) body.current.scrollTop = 0;
  }, [open, selected]);

  // Back returns to the row that opened the file, even if switching programs
  // remounted the pane. Wait for the list read to make that row focusable.
  useLayoutEffect(() => {
    if (!open || selected !== undefined || list.loading) return;
    const path = openedFile.current;
    if (path === undefined || body.current === null) return;
    openedFile.current = undefined;
    const row = Array.from(body.current.querySelectorAll<HTMLButtonElement>("[data-command-file]"))
      .find((button) => button.dataset.commandFile === path);
    if (row !== undefined) {
      row.focus({ preventScroll: true });
      body.current.scrollTop = listScrollTop.current;
    }
  }, [open, selected, list.loading]);

  const startListRead = (next: { current: ListPage; earlier: readonly ListPage[] }) => {
    setList((current) => ({ ...current, loading: true, error: undefined }));
    setPages(next);
  };
  const shown = list.page;
  const nextCursor = shown?.next_cursor;
  const canGoBack = !list.loading && pages.earlier.length > 0;
  const canGoNext = !list.loading && list.error === undefined && nextCursor !== undefined && shown !== undefined;
  const fileName = (path: string) => displayFilePath(command === "." ? path : path.slice(command.length + 1));
  return <section aria-label="Existing program">
    <p><strong>Connect {serviceTitle} to {command === "."
      ? "the program in the root Go package" : <code className="change-file-text">{command}</code>}.</strong></p>
    <p>The Builder can edit {command === "." ? "files in the root Go package" : "files directly in this folder"}
      {" "}and will add the service in <code className="change-file-text">{implementation}</code>.
      Highbay generates the API and transport code.</p>
    <LinkButton variant="text" onClick={(event) => {
      // The open pane already shows this program; a second press keeps it.
      if (open) return;
      setList((current) => ({ ...current, loading: true, error: undefined }));
      if (selected !== undefined) setFile({ kind: "loading" });
      setOpener(event.currentTarget);
      onOpen();
    }}>
      Browse {fileCount} existing {fileCount === 1 ? "file" : "files"}
    </LinkButton>
    {!open ? null : <DetailPane place="side"
      title={selected === undefined ? `Existing files in ${folder}` : fileName(selected)}
      returnTo={selected === undefined ? "the proposal" : "files"} returnFocusTo={opener}
      sub={selected === undefined
        ? shown === undefined ? undefined : <>Commit <code>{shortCommit(shown.commit)}</code></>
        : file.kind === "ready" ? <>Commit <code>{shortCommit(file.value.commit)}</code></> : undefined}
      bodyRef={body}
      back={selected === undefined ? undefined : { onClick: () => setSelected(undefined), ref: back }}
      onClose={() => {
        openedFile.current = undefined;
        setSelected(undefined);
        setOpener(undefined);
        onClose();
      }}>
      <div hidden={selected !== undefined} aria-busy={list.loading}>
        {shown === undefined ? null : <div className="workspace-actions" data-command-file-pages>
          <p role="status">{shown.paths.length === fileCount ? `${fileCount} ${fileCount === 1 ? "file" : "files"}`
            : `Files ${list.start + 1}–${list.start + shown.paths.length} of ${fileCount}`}</p>
          {shown.paths.length === fileCount && pages.earlier.length === 0 ? null : <>
            <Button variant="secondary" aria-disabled={!canGoBack} tabIndex={canGoBack ? undefined : -1} onClick={() => {
              const previous = pages.earlier.at(-1);
              if (!canGoBack || previous === undefined) return;
              startListRead({ current: previous, earlier: pages.earlier.slice(0, -1) });
            }}>Previous files</Button>
            <Button variant="secondary" aria-disabled={!canGoNext} tabIndex={canGoNext ? undefined : -1} onClick={() => {
              if (!canGoNext || nextCursor === undefined) return;
              startListRead({
                current: { cursor: nextCursor, start: list.start + shown.paths.length },
                earlier: [...pages.earlier, pages.current],
              });
            }}>Next files</Button>
          </>}
        </div>}
        {list.loading ? <p role="status">Loading files…</p> : null}
        {list.error === undefined ? null : <>
          <p role="alert">{list.error}</p>
          <Button variant="secondary" onClick={() => {
            setList((current) => ({ ...current, loading: true, error: undefined }));
            setListAttempt(listAttempt + 1);
          }}>Try again</Button>
        </>}
        {shown === undefined ? null : <Ledger label="Existing command files">
          {shown.paths.map((path) => <LedgerRow key={path}>
            <LinkButton variant="text" data-command-file={path} disabled={list.loading} onClick={() => {
              openedFile.current = path;
              listScrollTop.current = body.current?.scrollTop ?? 0;
              setFile({ kind: "loading" });
              setSelected(path);
            }}><code className="change-file-text">{fileName(path)}</code></LinkButton>
          </LedgerRow>)}
        </Ledger>}
      </div>
      {selected === undefined ? null : file.kind === "loading" ? <p role="status">Loading committed source…</p>
        : file.kind === "failed" ? <>
          <p role="alert">{file.message}</p>
          <Button variant="secondary" onClick={() => {
            setFile({ kind: "loading" });
            setFileAttempt(fileAttempt + 1);
          }}>Try again</Button>
        </> : <CommittedCommandSource source={file.value} />}
    </DetailPane>}
  </section>;
}

// CommittedCommandSource preserves line breaks in the text read from Git.
function CommittedCommandSource({ source }: { source: CheckedFileSource }) {
  if (source.content.type === "omitted") return <p>{source.content.value === "too_large"
    ? "This file is too large to show here." : "This file isn't text, so it can't be shown here."}</p>;
  const text = source.content.value;
  const finalNewline = text.endsWith("\n");
  const lines = text.split("\n");
  if (finalNewline) lines.pop();
  return <SourceCode label={displayFilePath(source.path)} finalNewline={finalNewline}
    lines={lines.map((line, index) => ({ text: line, number: index + 1 }))} />;
}
