// The files a passing baseline check's service boundary findings name,
// grouped by rule family, each opening beside the decision with its findings
// and the committed source, refused import lines marked.
import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Button, DetailPane, LinkButton, SourceCode } from "../../ui";
import type { Transport } from "../../transport";
import type { ServiceImportFile, ServiceImportFileGroup, ServiceImportGroup } from "../../types";

// FileList holds the pages read so far for one check.
interface FileList {
  groups: ServiceImportFileGroup[];
  nextCursor?: string;
  loading: boolean;
  error: string | null;
}

// OpenFile is the file the owner selected and its read.
interface OpenFile {
  path: string;
  file?: ServiceImportFile;
  error: string | null;
}

// ServiceImportFiles lists one check's affected files. Its host keys it by the
// check, so a replaced check starts a new list and closes any open file.
export function ServiceImportFiles({ opID, commit, summary, disabled, request }: {
  opID: string;
  commit: string;
  summary: readonly ServiceImportGroup[];
  disabled: boolean;
  request: Transport;
}) {
  const [list, setList] = useState<FileList>({ groups: [], loading: true, error: null });
  const [cursor, setCursor] = useState<string>();
  const [attempt, setAttempt] = useState(0);
  const [open, setOpen] = useState<OpenFile | null>(null);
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

  const selected = open?.path;
  useEffect(() => {
    if (selected === undefined) return;
    const controller = new AbortController();
    void request("get_service_import_file", { op_id: opID, commit, path: selected }, controller.signal).then((read) => {
      if (controller.signal.aborted) return;
      setOpen((current) => current?.path !== selected ? current
        : read.ok ? { path: selected, file: read.result, error: null }
        : { path: selected, error: read.message });
    });
    return () => controller.abort();
  }, [request, opID, commit, selected, fileAttempt]);

  return (
    <div className="service-import-files">
      <ul className="adoption-findings">
        {shownGroups(list.groups, summary).map((group) => (
          <li key={group.key}>
            <div className="adoption-finding-head"><strong>{group.policy}</strong></div>
            <ul className="service-import-file-list">
              {group.files.map((path) => (
                <li key={path}>
                  <LinkButton variant="text" aria-current={selected === path || undefined}
                    onClick={() => { if (selected !== path) setOpen({ path, error: null }); }}>
                    <code>{path}</code>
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
      {open === null ? null : besideTheStage(
        <DetailPane place="side" title={open.path} returnTo="the affected files" onClose={() => setOpen(null)}>
          <ServiceImportFileDetail open={open} onRetry={() => {
            setOpen({ path: open.path, error: null });
            setFileAttempt((n) => n + 1);
          }} />
        </DetailPane>,
      )}
    </div>
  );
}

// besideTheStage mounts a side pane directly in the workspace view, where the
// stage reflows beside it (detail-pane.css) instead of sitting under it.
function besideTheStage(pane: React.ReactElement): React.ReactNode {
  const view = typeof document === "undefined" ? null : document.getElementById("highbay-workspace-view");
  return view === null ? pane : createPortal(pane, view);
}

// ServiceImportFileDetail states why each finding refuses the file, then shows
// the committed source with the refused import lines marked.
function ServiceImportFileDetail({ open, onRetry }: { open: OpenFile; onRetry: () => void }) {
  if (open.error !== null) {
    return (
      <div className="service-import-detail">
        <p className="workspace-error" role="alert">{open.error}</p>
        <div className="adoption-actions"><Button variant="secondary" onClick={onRetry}>Try again</Button></div>
      </div>
    );
  }
  if (open.file === undefined) return <p role="status">Loading the checked file…</p>;
  const { file } = open;
  return (
    <div className="service-import-detail">
      <ul className="service-import-findings">
        {file.findings.map((finding, index) => (
          <li key={index}>
            <strong>{finding.policy}</strong>
            <p>{finding.message}</p>
          </li>
        ))}
      </ul>
      {file.content.type === "source" ? (
        <SourceCode label={file.path} lines={sourceLines(file.content.value.text, file.content.value.refused_lines)} />
      ) : (
        <p className="adoption-baseline-copy">
          {file.content.value === "too_large"
            ? "This file is too large to show here. The findings above name each refused import."
            : "This file isn't text, so it can't be shown here."}
        </p>
      )}
    </div>
  );
}

// shownGroups lists the families read from the check. Until the first page
// arrives, the saved summary shows each family's first file, which already
// opens, so the review never starts empty. Both key a family by its wording,
// which one function derives for both, so a row the owner opened from the
// summary stays the same element when the list arrives and keeps its focus.
function shownGroups(read: readonly ServiceImportFileGroup[], summary: readonly ServiceImportGroup[]) {
  return read.length > 0
    ? read.map((group) => ({ key: group.policy, policy: group.policy, files: group.files }))
    : summary.map((group) => ({ key: group.policy, policy: group.policy, files: [group.file] }));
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
