// File categories keep the size and risk of a checked change visible while a
// project owner finds and opens one exact path from the saved review.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { displayFilePath, filePathGroups } from "../../domain/file-paths";
import { repairFileChangeLabel } from "../../domain/test-repair";
import type { RepairFileChange } from "../../types";
import { Badge, Button, LinkButton, TextInput } from "../../ui";

// Cleanup supplies retired paths. Repair also supplies each file's change kind.
type ReviewFile = string | RepairFileChange;

interface ReviewFileGroupProps {
  heading: string;
  files: readonly ReviewFile[];
  note?: string;
  tone?: "note" | "warning";
  disabled: boolean;
  onOpen: (path: string) => void;
}

// Short categories fit without a separate action. A long category shows only
// a few examples by default and keeps even an unfiltered results page bounded.
const previewFileCount = 5;
const pageFileCount = 8;

const fileChangeBadgeVariant: Record<RepairFileChange["change"], "success" | "warning" | "destructive"> = {
  added: "success",
  modified: "warning",
  deleted: "destructive",
};

// ReviewFileGroup keeps search and paging local to the mounted review. Its
// caller keys the group by the checked commit and review ID so closing a file
// or receiving a fresh copy of the same review leaves that state intact.
export function ReviewFileGroup({ heading, files, note, tone, disabled, onOpen }: ReviewFileGroupProps) {
  const headingID = useId();
  const resultsID = useId();
  const input = useRef<HTMLInputElement>(null);
  const [expanded, setExpanded] = useState(false);
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const large = files.length > previewFileCount;
  const showFinder = large && expanded;
  const filtering = showFinder && query !== "";
  const matches = filtering ? matchingFiles(files, query) : files;
  const lastPage = Math.max(0, Math.ceil(matches.length / pageFileCount) - 1);
  const currentPage = Math.min(page, lastPage);
  const start = currentPage * pageFileCount;
  const shown = showFinder ? matches.slice(start, start + pageFileCount) :
    large ? files.slice(0, previewFileCount) : files;
  const groups = filePathGroups(shown, filePath);

  useLayoutEffect(() => {
    if (showFinder) input.current?.focus({ preventScroll: true });
  }, [showFinder]);

  return (
    <section className="repair-file-group" data-tone={tone} aria-labelledby={headingID}>
      <h3 id={headingID}>{heading} <span className="repair-file-count">({files.length.toLocaleString()})</span></h3>
      {note === undefined ? null : <p className="repair-copy">{note}</p>}
      {large ? (
        <div>
          <Button variant="secondary" aria-expanded={showFinder} aria-controls={resultsID}
            aria-describedby={headingID} onClick={() => setExpanded(!showFinder)}>
            {showFinder ? "Show preview" : "Browse files"}
          </Button>
        </div>
      ) : null}
      <div id={resultsID} className="repair-file-results">
        {showFinder ? (
          <label className="repair-file-filter">
            Filter by path
            <TextInput ref={input} type="search" value={query} onChange={(event) => {
              setQuery(event.target.value);
              setPage(0);
            }} />
          </label>
        ) : null}
        {showFinder ? (
          <div className="repair-file-pages">
            <p role="status" className="repair-copy">
              {matches.length === 0 ? "No files match this path." :
                `${(start + 1).toLocaleString()}–${(start + shown.length).toLocaleString()} of ${matches.length.toLocaleString()}`}
            </p>
            {matches.length === 0 ? (
              <Button variant="secondary" onClick={() => {
                setQuery("");
                setPage(0);
                input.current?.focus({ preventScroll: true });
              }}>
                Clear filter
              </Button>
            ) : null}
            {lastPage > 0 ? (
              <div className="repair-check-actions">
                <Button variant="secondary" disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}>
                  Previous files
                </Button>
                <Button variant="secondary" disabled={currentPage === lastPage} onClick={() => setPage(currentPage + 1)}>
                  Next files
                </Button>
              </div>
            ) : null}
          </div>
        ) : null}
        {shown.length === 0 ? null : (
          <ul className="repair-file-list">
            {Array.from(groups).flatMap(([directory, siblings]) => {
              const grouped = directory !== "" && siblings.length > 1 && !filtering;
              return [
                grouped ? (
                  <li key={`directory:${directory}`} className="repair-file-directory" aria-hidden="true">
                    <code>{displayFilePath(directory)}</code>
                  </li>
                ) : null,
                ...siblings.map((file) => {
                  const path = filePath(file);
                  return (
                    <li key={`file:${path}`} className="repair-file-row">
                      <LinkButton variant="text" disabled={disabled} aria-label={`Open ${displayFilePath(path)}`} onClick={(event) => {
                        event.currentTarget.focus({ preventScroll: true });
                        onOpen(path);
                      }}>
                        <code>{displayFilePath(grouped ? path.slice(directory.length) : path)}</code>
                      </LinkButton>
                      {typeof file === "string" ? null : (
                        <Badge variant={fileChangeBadgeVariant[file.change]}>{repairFileChangeLabel(file.change)}</Badge>
                      )}
                    </li>
                  );
                }),
              ];
            })}
          </ul>
        )}
      </div>
    </section>
  );
}

// filePath returns the original Git path for display, search and selection.
function filePath(file: ReviewFile): string {
  return typeof file === "string" ? file : file.path;
}

// matchingFiles accepts visible escapes and original path substrings. A query
// matching a whole visible label takes precedence over other path matches.
function matchingFiles(files: readonly ReviewFile[], query: string): ReviewFile[] {
  const folded = query.toLowerCase();
  const matches: ReviewFile[] = [];
  for (const file of files) {
    const path = filePath(file);
    const label = displayFilePath(path);
    if (label === query) matches.unshift(file);
    else if (label.toLowerCase().includes(folded) || path.toLowerCase().includes(folded)) matches.push(file);
  }
  return matches;
}
