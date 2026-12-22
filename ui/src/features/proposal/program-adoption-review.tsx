// Before Agreement, show what the new service will change in an existing Go program.
import React, { useEffect, useId, useState } from "react";
import { Button, DetailPane, Ledger, LedgerRow, LinkButton, SourceCode } from "../../ui";
import { shortCommit } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { CheckedFileSource, ProposalCommandFiles } from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";

// FileRead holds the source read for the file on screen.
type FileRead = { kind: "loading" } | { kind: "failed"; message: string } | { kind: "ready"; value: CheckedFileSource };

// ProgramAdoptionReview keeps the plan separate from the existing files the
// Builder could change, and reads file names and source only when opened.
export function ProgramAdoptionReview({
  changeID, revision, serviceTitle, command, implementation, fileCount, request,
}: {
  changeID: string;
  revision: string;
  serviceTitle: string;
  command: string;
  implementation: string;
  fileCount: number;
  request: WorkspaceRequest;
}) {
  const groupID = useId();
  const [expanded, setExpanded] = useState(false);
  const [cursors, setCursors] = useState<string[]>([]);
  const [listAttempt, setListAttempt] = useState(0);
  const [list, setList] = useState<{ page?: ProposalCommandFiles; loading: boolean; error?: string }>({ loading: true });
  const [selected, setSelected] = useState<{ path: string; opener: HTMLButtonElement }>();
  const [fileAttempt, setFileAttempt] = useState(0);
  const [file, setFile] = useState<FileRead>({ kind: "loading" });
  const cursor = cursors.at(-1);

  useEffect(() => {
    if (!expanded) return;
    const controller = new AbortController();
    void request("list_proposal_command_files", {
      change_id: changeID, request_revision: revision, cursor,
    }, controller.signal).then((result) => {
      if (!controller.signal.aborted) setList((current) => result.ok
        ? { loading: false, page: result.result }
        : { loading: false, page: current.page, error: result.message });
    });
    return () => controller.abort();
  }, [request, changeID, revision, expanded, cursor, listAttempt]);

  useEffect(() => {
    if (selected === undefined) return;
    const controller = new AbortController();
    void request("get_proposal_command_file", {
      change_id: changeID, request_revision: revision, path: selected.path,
    }, controller.signal).then((result) => {
      if (!controller.signal.aborted) setFile(result.ok
        ? { kind: "ready", value: result.result } : { kind: "failed", message: result.message });
    });
    return () => controller.abort();
  }, [request, changeID, revision, selected, fileAttempt]);

  const next = list.page?.next_cursor;
  const canGoBack = !list.loading && cursors.length > 0;
  const canGoNext = !list.loading && list.error === undefined && next !== undefined;
  const startListRead = () => setList((current) => ({ page: current.page, loading: true }));
  return <section aria-label="Existing program">
    <p><strong>Connect {serviceTitle} to {command === "."
      ? "the program in the root Go package" : <code className="change-file-text">{command}</code>}.</strong></p>
    <p>The Builder can edit {command === "." ? "files in the root Go package" : "files directly in this folder"}
      {" "}and will add the service in <code className="change-file-text">{implementation}</code>.
      Highbay generates the API and transport code.</p>
    <LinkButton variant="text" aria-controls={groupID} aria-expanded={expanded} onClick={() => {
      if (expanded) setSelected(undefined);
      else startListRead();
      setExpanded(!expanded);
    }}>
      {expanded ? "Hide" : "Browse"} {fileCount} existing {fileCount === 1 ? "file" : "files"}
    </LinkButton>
    <div id={groupID} hidden={!expanded} aria-busy={list.loading}>
      {list.page === undefined || list.page.paths.length === fileCount ? null : <div className="workspace-actions" data-command-file-pages>
        <Button variant="secondary" aria-disabled={!canGoBack} tabIndex={canGoBack ? undefined : -1} onClick={() => {
          if (!canGoBack) return;
          startListRead();
          setCursors(cursors.slice(0, -1));
        }}>Previous files</Button>
        <Button variant="secondary" aria-disabled={!canGoNext} tabIndex={canGoNext ? undefined : -1} onClick={() => {
          if (!canGoNext || next === undefined) return;
          startListRead();
          setCursors([...cursors, next]);
        }}>Next files</Button>
      </div>}
      {list.loading ? <p role="status">Loading command files…</p> : null}
      {list.error === undefined ? null : <>
        <p role="alert">{list.error}</p>
        <Button variant="secondary" onClick={() => {
          startListRead();
          setListAttempt(listAttempt + 1);
        }}>Try again</Button>
      </>}
      {list.page === undefined ? null : <Ledger label="Existing command files">
        {list.page.paths.map((path) => <LedgerRow key={path}>
          <LinkButton variant="text" disabled={list.loading} onClick={(event) => {
            setFile({ kind: "loading" });
            setSelected({ path, opener: event.currentTarget });
          }}><code className="change-file-text">{displayFilePath(path)}</code></LinkButton>
        </LedgerRow>)}
      </Ledger>}
    </div>
    {selected === undefined ? null : <DetailPane key={selected.path} place="side" title={displayFilePath(selected.path)}
      returnTo="command files" returnFocusTo={selected.opener}
      sub={file.kind === "ready" ? <>Commit <code>{shortCommit(file.value.commit)}</code></> : undefined}
      onClose={() => setSelected(undefined)}>
      {file.kind === "loading" ? <p role="status">Loading committed source…</p> : file.kind === "failed" ? <>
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
