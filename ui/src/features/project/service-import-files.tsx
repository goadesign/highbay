// The files a passing baseline check's service boundary findings name,
// grouped by rule family, each opening beside the decision with its findings
// and the committed source, refused import lines marked.
import React, { useEffect, useState } from "react";
import { Button, DetailPane, LinkButton, SourceCode } from "../../ui";
import { displayFilePath } from "../../domain/file-paths";
import type { Transport } from "../../transport";
import type { ServiceImportFile, ServiceImportFileGroup, ServiceImportGroup } from "../../types";

// FileList holds the pages read so far for one check.
interface FileList {
  groups: ServiceImportFileGroup[];
  nextCursor?: string;
  loading: boolean;
  error: string | null;
}

// FileRead is the read of the selected file.
interface FileRead {
  path: string;
  file?: ServiceImportFile;
  error: string | null;
}

// ServiceImportFiles lists one check's affected files. Its host keys it by the
// check, so a replaced check starts a new list. Which file is open belongs to
// the adoption controller, which shows one evidence pane at a time.
export function ServiceImportFiles({ opID, commit, summary, selected, disabled, request, onOpen, onClose }: {
  opID: string;
  commit: string;
  summary: readonly ServiceImportGroup[];
  selected: string | undefined;
  disabled: boolean;
  request: Transport;
  onOpen: (path: string) => void;
  onClose: () => void;
}) {
  const [list, setList] = useState<FileList>({ groups: [], loading: true, error: null });
  const [cursor, setCursor] = useState<string>();
  const [attempt, setAttempt] = useState(0);
  const [read, setRead] = useState<FileRead | null>(null);
  const [fileAttempt, setFileAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    setList((current) => ({ ...current, loading: true, error: null }));
    void request("list_service_import_files", { op_id: opID, commit, cursor }, controller.signal).then((read) => {
      if (controller.signal.aborted) return;
      if (!read.ok) {
        setList((current) => ({ ...current, loading: false, error: read.message }));
        return;
      }
      setList((current) => ({
        groups: appendPage(cursor === undefined ? [] : current.groups, read.result.groups),
        nextCursor: read.result.next_cursor,
        loading: false,
        error: null,
      }));
    });
    return () => controller.abort();
  }, [request, opID, commit, cursor, attempt]);

  useEffect(() => {
    if (selected === undefined) return;
    const controller = new AbortController();
    setRead({ path: selected, error: null });
    void request("get_service_import_file", { op_id: opID, commit, path: selected }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      setRead(result.ok ? { path: selected, file: result.result, error: null } : { path: selected, error: result.message });
    });
    return () => controller.abort();
  }, [request, opID, commit, selected, fileAttempt]);

  return (
    <div className="adoption-file-group">
      <ul className="adoption-findings">
        {shownGroups(list.groups, summary).map((group) => (
          <li key={group.key}>
            <div className="adoption-finding-head"><strong>{group.policy}</strong></div>
            <ul className="adoption-file-list">
              {group.files.map((path) => (
                <li key={path}>
                  <LinkButton variant="text" aria-current={selected === path || undefined}
                    onClick={() => { if (selected !== path) onOpen(path); }}>
                    <code>{displayFilePath(path)}</code>
                  </LinkButton>
                </li>
              ))}
            </ul>
          </li>
        ))}
      </ul>
      {list.error === null ? null : <p className="workspace-error" role="alert">{list.error}</p>}
      {list.nextCursor === undefined && list.error === null ? null : (
        <div className="adoption-actions">
          <Button variant="secondary" disabled={disabled || list.loading}
            onClick={() => list.error === null ? setCursor(list.nextCursor) : setAttempt((n) => n + 1)}>
            {list.loading ? "Loading…" : list.error === null ? "Show more files" : "Try again"}
          </Button>
        </div>
      )}
      {selected === undefined ? null : (
        // A new key per file gives each pane its own opener, so closing
        // returns focus to the row that opened the file now shown.
        <DetailPane key={selected} place="side" title={displayFilePath(selected)} returnTo="the affected files" onClose={onClose}>
          <ServiceImportFileDetail read={read?.path === selected ? read : { path: selected, error: null }}
            onRetry={() => setFileAttempt((n) => n + 1)} />
        </DetailPane>
      )}
    </div>
  );
}

// ServiceImportFileDetail states why each finding refuses the file, then shows
// the committed source with the refused import lines marked.
function ServiceImportFileDetail({ read, onRetry }: { read: FileRead; onRetry: () => void }) {
  if (read.error !== null) {
    return (
      <div className="service-import-detail">
        <p className="workspace-error" role="alert">{read.error}</p>
        <div className="adoption-actions"><Button variant="secondary" onClick={onRetry}>Try again</Button></div>
      </div>
    );
  }
  if (read.file === undefined) return <p role="status">Loading the checked file…</p>;
  const { file } = read;
  return (
    <div className="service-import-detail">
      <ul className="service-import-findings">
        {file.findings.map((finding, index) => (
          <li key={index}>
            <strong>{finding.policy}</strong>
            <p>{asSentence(finding.message)}</p>
          </li>
        ))}
      </ul>
      {file.content.type === "source" ? (
        <SourceCode label={displayFilePath(file.path)} lines={sourceLines(file.content.value.text, file.content.value.refused_lines)}
          finalNewline={file.content.value.text.endsWith("\n")} />
      ) : (
        <p className="adoption-baseline-copy">
          {file.content.value === "too_large"
            ? "This file is too large to show here. The findings above say what the check refused."
            : "This file isn't text, so it can't be shown here."}
        </p>
      )}
    </div>
  );
}

// asSentence starts a check's recorded explanation with a capital letter. The
// check writes it to follow a file name ("refunds.go: imports …"); beside a
// heading it reads as its own sentence.
function asSentence(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}

// shownGroups lists the families read from the check, then each family the
// pages read so far have not reached yet with its first file from the saved
// summary, so the review never starts empty and no file the owner can open
// disappears while pages load. Both key a family by its wording, which one
// function derives for both, so an opened row stays the same element when its
// family's page arrives and keeps its focus.
function shownGroups(read: readonly ServiceImportFileGroup[], summary: readonly ServiceImportGroup[]) {
  const reached = new Set(read.map((group) => group.policy));
  return [
    ...read.map((group) => ({ key: group.policy, policy: group.policy, files: group.files })),
    ...summary.filter((group) => !reached.has(group.policy))
      .map((group) => ({ key: group.policy, policy: group.policy, files: [group.file] })),
  ];
}

// appendPage continues a family that the previous page ended in and adds the
// families that follow it.
function appendPage(groups: ServiceImportFileGroup[], page: ServiceImportFileGroup[]): ServiceImportFileGroup[] {
  const merged = [...groups];
  for (const group of page) {
    const last = merged.at(-1);
    if (last?.category === group.category) {
      merged[merged.length - 1] = { ...last, files: [...last.files, ...group.files] };
    } else {
      merged.push(group);
    }
  }
  return merged;
}

// sourceLines numbers each physical line and marks the refused ones. A final
// newline ends the last line rather than starting another.
function sourceLines(text: string, refused: readonly number[]): React.ComponentProps<typeof SourceCode>["lines"] {
  const marked = new Set(refused);
  const rows = text.split("\n");
  if (text.endsWith("\n")) rows.pop();
  return rows.map((row, index) => marked.has(index + 1)
    ? { text: row, number: index + 1, mark: "finding" }
    : { text: row, number: index + 1 });
}
