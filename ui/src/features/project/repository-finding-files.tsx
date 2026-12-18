// Files named by one repository finding, with further paths loaded on request.
import React, { useEffect, useState } from "react";
import { Button, DetailPane, LinkButton, SourceCode } from "../../ui";
import { shortCommit } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { Transport } from "../../transport";
import type { GetRepositoryFindingFileRequest, RepositoryFindingFilePage, RepositoryFindingFileSummary } from "../../types";
import type { RepositoryFindingRead } from "../../workspace-adoption-controller";

// FindingFilePage keeps the preview visible until a successful first page.
// Subsequent pages append to the same list, keeping the open file row in place.
type FindingFilePage = {
  page?: RepositoryFindingFilePage;
  read?: { state: "loading"; cursor?: string } | { state: "failed"; message: string; stale: boolean };
};

// RepositoryFindingFiles displays a finding's paths and opens regular files. The host
// keys it by the server's selection and remounts it on an explicit recheck.
export function RepositoryFindingFiles({ files, selected, request, disabled, onOpen, onRecheck }: {
  files: RepositoryFindingFileSummary;
  selected: string | undefined;
  request: Transport;
  disabled: boolean;
  onOpen: (selected: GetRepositoryFindingFileRequest) => void;
  onRecheck: () => void;
}) {
  const { selection, preview } = files;
  const [list, setList] = useState<FindingFilePage>({});
  const { read } = list;
  useEffect(() => {
    if (read?.state !== "loading") return;
    const controller = new AbortController();
    void request("list_repository_finding_files", { selection, cursor: read.cursor }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      setList((current) => result.ok ? {
        page: {
          ...result.result,
          files: [...(current.page?.files ?? []), ...result.result.files],
        },
      } : {
        page: current.page,
        read: { state: "failed", message: result.message, stale: result.status === 409 },
      });
    });
    return () => controller.abort();
  }, [read, request, selection]);

  const paths = list.page?.files ?? preview;
  const total = list.page?.total ?? files.total;
  const hasMore = list.page === undefined ? paths.length < total : list.page.next_cursor !== undefined;
  const failed = read?.state === "failed" ? read : undefined;
  const loading = read?.state === "loading";
  return (
    <div className="adoption-file-group">
      <ul className="adoption-file-list" aria-label="Affected files">
        {paths.map(({ path, regular }) => (
          <li key={path}>
            {regular ? (
              <LinkButton variant="text" disabled={disabled || failed?.stale === true} aria-current={selected === path || undefined}
                onClick={() => onOpen({ selection, path })}>
                <code>{displayFilePath(path)}</code>
              </LinkButton>
            ) : (
              <div className="adoption-path-only">
                <code>{displayFilePath(path)}</code>
                <span className="adoption-baseline-copy">Non-regular file</span>
              </div>
            )}
          </li>
        ))}
      </ul>
      {failed === undefined ? null : (
        <p className="workspace-error" role="alert">
          {failed.stale ? "The repository changed since these files were listed." : failed.message}
        </p>
      )}
      {!hasMore ? null : (
        <div className="adoption-actions">
          <span className="adoption-baseline-copy">{paths.length} of {total} files</span>
          <Button variant="secondary" disabled={disabled || loading} onClick={() => {
            if (failed?.stale === true) {
              onRecheck();
              return;
            }
            setList({ page: list.page, read: { state: "loading", cursor: list.page?.next_cursor } });
          }}>
            {loading ? "Loading files…" : failed?.stale ? "Check again" : failed !== undefined ? "Try again" : "Show more files"}
          </Button>
        </div>
      )}
    </div>
  );
}

// RepositoryFindingFilePane reads one file beside Discover and labels its
// source from the served version, including working files before Git has HEAD.
export function RepositoryFindingFilePane({ read, disabled, onClose, onRetry, onRecheck }: {
  read: RepositoryFindingRead;
  disabled: boolean;
  onClose: () => void;
  onRetry: () => void;
  onRecheck: () => void;
}) {
  const file = read.status === "ready" ? read.file : undefined;
  const text = file?.content.type === "text" ? file.content.value : undefined;
  const lines = text === undefined ? [] : text.split("\n");
  const finalNewline = text?.endsWith("\n") === true;
  if (finalNewline) lines.pop();
  const version = file === undefined ? undefined
    : file.version.type === "committed" ? `Commit ${shortCommit(file.version.value)}` : "Current local file";
  return (
    <DetailPane place="side" title={displayFilePath(read.selected.path)} sub={version} returnTo="the affected files" onClose={onClose}>
      {read.status === "loading" ? <p role="status">Loading file…</p> : null}
      {read.status === "stale" || read.status === "unavailable" ? (
        <>
          <p className="workspace-error" role="alert">{read.status === "stale"
            ? "This file is no longer available for the finding you opened." : read.message}</p>
          <Button variant="secondary" disabled={disabled} onClick={read.status === "stale" ? onRecheck : onRetry}>
            {read.status === "stale" ? "Check again" : "Try again"}
          </Button>
        </>
      ) : null}
      {file?.content.type === "omitted" ? (
        <p>{file.content.value === "too_large" ? "This file is too large to show here." : "This file isn’t text."}</p>
      ) : text === "" ? <p>This file is empty.</p> : text === undefined || file === undefined ? null : (
        <SourceCode label={displayFilePath(file.path)} lines={lines.map((text, index) => ({ text, number: index + 1 }))}
          finalNewline={finalNewline} />
      )}
    </DetailPane>
  );
}
