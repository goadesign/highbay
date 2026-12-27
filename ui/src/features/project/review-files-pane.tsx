// ReviewFilesPane keeps one indexed list for a saved repair or cleanup.
import React, { useEffect, useRef, useState } from "react";
import { displayFilePath } from "../../domain/file-paths";
import { repairFileChangeLabel, type ReviewedFile } from "../../domain/test-repair";
import { Button, DetailPane, FileReviewPager, FileReviewRows, TextInput, useFocusOnRemoval, type ActionAvailability } from "../../ui";

const pageSize = 8;

interface ReviewFilesPaneProps {
  title: string;
  returnTo: string;
  files?: readonly ReviewedFile[];
  opener?: HTMLElement;
  availability?: ActionAvailability;
  disabled?: boolean;
  onClose: () => void;
  onReopen: () => void;
  onOpenFile: (path: string) => void;
  onOpenDiff?: (opener: HTMLElement) => void;
  filePane?: React.ReactNode;
}

// ReviewFilesPane remains mounted during a file read so Back can restore the
// search, page, scroll and exact row. A replaced check supplies no files.
export function ReviewFilesPane({
  title, returnTo, files, opener, availability, disabled = false, onClose, onReopen, onOpenFile, onOpenDiff, filePane,
}: ReviewFilesPaneProps) {
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const body = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const recoverFocus = useFocusOnRemoval(heading);
  const search = useRef<HTMLInputElement>(null);
  const position = useRef<{ path: string; top: number } | undefined>(undefined);
  const showingFile = filePane !== undefined;
  const current = files ?? [];
  const term = query.trim().toLowerCase();
  const matches = term === "" ? current : current.filter(({ path }) =>
    path.toLowerCase().includes(term) || displayFilePath(path).toLowerCase().includes(term));
  const start = page * pageSize;
  const shown = matches.slice(start, start + pageSize);

  useEffect(() => {
    if (showingFile || position.current === undefined || body.current === null) return;
    const saved = position.current;
    position.current = undefined;
    const row = Array.from(body.current.querySelectorAll<HTMLButtonElement>("button[data-file-key]"))
      .find((button) => button.dataset.fileKey === saved.path);
    body.current.scrollTop = saved.top;
    (row ?? search.current)?.focus({ preventScroll: true });
  }, [showingFile]);

  if (showingFile) return <>{filePane}</>;
  return (
    <DetailPane place="side" title={title} returnTo={returnTo} returnFocusTo={opener}
      bodyRef={body} headingRef={heading} onClose={onClose}>
      {files === undefined ? (
        <>
          <p role="status">A newer check replaced this review.</p>
          <Button variant="secondary" availability={availability} disabled={disabled} onClick={onReopen}>Return to review</Button>
        </>
      ) : (
        <div className="file-review-list" ref={recoverFocus}>
          {onOpenDiff === undefined ? null : (
            <Button ref={recoverFocus} variant="secondary" availability={availability} disabled={disabled}
              onClick={(event) => onOpenDiff(event.currentTarget)}>View full diff</Button>
          )}
          <label className="repair-file-filter">
            Find a file
            <TextInput ref={search} type="search" value={query} onChange={(event) => {
              setQuery(event.target.value);
              setPage(0);
              position.current = undefined;
            }} />
          </label>
          {matches.length === 0 ? (
            <p role="status">{term === "" ? "The review has no changed files." : "No files match this path."}</p>
          ) : (
            <>
              <FileReviewPager offset={start} shown={shown.length} total={matches.length} matching={term !== ""}
                navigation={matches.length <= pageSize ? undefined : {
                  busy: false,
                  onPrevious: page === 0 ? undefined : () => setPage(page - 1),
                  onNext: start + shown.length === matches.length ? undefined : () => setPage(page + 1),
                }} />
              <FileReviewRows label="Changed files" availability={availability} disabled={disabled}
                files={shown.map((file) => ({
                  key: file.path, name: displayFilePath(file.path), status: repairFileChangeLabel(file.change),
                }))}
                onOpen={(path) => {
                  position.current = { path, top: body.current?.scrollTop ?? 0 };
                  onOpenFile(path);
                }} />
            </>
          )}
        </div>
      )}
    </DetailPane>
  );
}
