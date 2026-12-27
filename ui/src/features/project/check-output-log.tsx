// Read the saved output in sections and search or copy across those sections.
import React, { useEffect, useRef, useState } from "react";
import { Button, CheckLogText, DropdownItem, DropdownMenu, Icon, LinkButton, TextInput, type ActionAvailability } from "../../ui";
import type { BaselineOutputState } from "../../domain/adoption";
import { formatBytes } from "../../domain/attachments";
import { findCheckLogMatch, type CheckLogMatch, type CheckLogSection } from "../../domain/check-log";

interface CheckOutputLogProps {
  output: BaselineOutputState;
  availability?: ActionAvailability;
  disabled?: boolean;
  onLoadMore: () => void;
}

// CheckOutputLog shows the available evidence and the status of an unfinished read.
export function CheckOutputLog({
  output, availability, disabled = false, onLoadMore,
}: CheckOutputLogProps) {
  const { pages, selection, loading, error, droppedBytes, nextCursor } = output;
  const atTest = selection?.kind === "test";
  const cursor = atTest ? selection.failure.output_cursor : undefined;
  if (atTest && cursor === undefined) {
    return <>
      <h3>Saved test output</h3>
      <p className="adoption-baseline-copy">The saved log has no starting point for this test.</p>
    </>;
  }
  const missing = error?.status === 404;
  const complete = !atTest && nextCursor === undefined && error === null && !loading;
  const heading = atTest ? <h3>Saved test output</h3> : null;
  const status = (
    <>
      {!atTest && droppedBytes === 0 ? null : (
        <p className="adoption-output-meta">
          {atTest ? "Starts at this test and can include later tests. " : null}
          {droppedBytes === 0 ? null : <>Original output truncated. {formatBytes(droppedBytes)} omitted.</>}
        </p>
      )}
      {error === null ? null : missing ? (
        <p className="adoption-baseline-copy">The saved check log is unavailable.</p>
      ) : (
        <div className="check-output-actions" role="alert">
          <p>{error.message}</p>
          <LinkButton variant="text" availability={availability} disabled={disabled} onClick={onLoadMore}>Retry log read</LinkButton>
        </div>
      )}
      {loading ? <p role="status" className="adoption-output-meta">Reading saved output…</p> : null}
    </>
  );
  return (
    <>
      {pages.length > 0 ? (
        <LoadedOutput key={cursor ?? "full"} pages={pages} loading={loading} complete={complete}
          scrollWithinLog={atTest} heading={heading} status={status} />
      ) : (
        <>
          {heading}{status}
          {loading || error !== null ? null : <p className="adoption-baseline-copy">This check saved no output.</p>}
        </>
      )}
      {atTest && nextCursor !== undefined && error === null ? (
        <div className="adoption-actions check-output-pagination">
          <Button variant="secondary" availability={availability} disabled={disabled || loading} onClick={onLoadMore}>Load more output</Button>
        </div>
      ) : null}
    </>
  );
}

// LoadedOutput keeps one scrollable log and lets the browser skip offscreen
// layout. Find scans all received sections and Copy reads them in order.
function LoadedOutput({ pages, complete, loading, scrollWithinLog, heading, status }: {
  pages: readonly CheckLogSection[];
  complete: boolean;
  loading: boolean;
  scrollWithinLog: boolean;
  heading: React.ReactNode;
  status: React.ReactNode;
}) {
  const [findOpen, setFindOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [searchFrom, setSearchFrom] = useState<CheckLogMatch>({ page: 0, offset: 0 });
  const [match, setMatch] = useState<(CheckLogMatch & { requestedFrom: CheckLogMatch }) | null>();
  const [copyStatus, setCopyStatus] = useState("");
  const searchInput = useRef<HTMLInputElement>(null);
  const searchBar = useRef<HTMLDivElement>(null);
  const focusSearch = useRef(false);
  const output = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (query === "" || loading) return;
    const controller = new AbortController();
    void findCheckLogMatch(pages, query, searchFrom, controller.signal).then((found) => {
      if (controller.signal.aborted) return;
      setMatch(found === null ? null : { ...found, requestedFrom: searchFrom });
    });
    return () => controller.abort();
  }, [query, pages, searchFrom, loading]);

  function updateQuery(value: string) {
    setQuery(value);
    setMatch(undefined);
    setSearchFrom({ page: 0, offset: 0 });
  }

  function closeFind() {
    setFindOpen(false);
    updateQuery("");
    output.current?.focus({ preventScroll: true });
  }

  async function copyOutput() {
    try {
      await navigator.clipboard.writeText(pages.map(({ text }) => text).join(""));
      setCopyStatus(complete ? "Saved output copied." : "Loaded output copied.");
    } catch {
      setCopyStatus("Clipboard unavailable. Select and copy text from the log.");
    }
  }

  return (
    <>
      <div className="check-output-tools">
        {heading}
        <DropdownMenu label="Check log options" trigger={<Icon name="more" />}
          onClosed={() => {
            if (!focusSearch.current) return;
            focusSearch.current = false;
            searchInput.current?.focus();
          }}>
          <DropdownItem disabled={loading} onSelect={() => {
            focusSearch.current = true;
            setFindOpen(true);
          }}>
            <Icon name="search" /> Find in {complete ? "saved" : "loaded"} output
          </DropdownItem>
          <DropdownItem disabled={loading} onSelect={() => void copyOutput()}>
            <Icon name="copy" /> Copy {complete ? "saved" : "loaded"} output
          </DropdownItem>
        </DropdownMenu>
      </div>
      {status}
      {findOpen ? (
        <div className="check-output-search" ref={searchBar} onKeyDown={(event) => {
          if (event.key === "Escape") {
            event.stopPropagation();
            closeFind();
          }
        }}>
          <TextInput ref={searchInput} type="search" aria-label="Find in check output"
            placeholder={complete ? "Find in saved output" : "Find in loaded output"}
            value={query} onChange={(event) => updateQuery(event.target.value)} />
          <Button variant="ghost" aria-label="Next match" title="Next match"
            disabled={loading || !match}
            onClick={() => {
              if (!match) return;
              setSearchFrom({ page: match.page, offset: match.offset + query.length });
            }}>
            <Icon name="down" />
          </Button>
          <Button variant="ghost" aria-label="Close find" title="Close find" onClick={closeFind}>
            <Icon name="close" />
          </Button>
        </div>
      ) : null}
      {query !== "" && match === null ? (
        <p role="status" className="adoption-output-meta">No match in {complete ? "saved" : "loaded"} output.</p>
      ) : null}
      {copyStatus === "" ? null : <p role="status" className="adoption-output-meta">{copyStatus}</p>}
      <CheckLogText pages={pages} match={match} matchLength={query.length} matchRequest={match?.requestedFrom}
        outputRef={output} searchBar={searchBar} scrollWithinLog={scrollWithinLog} loading={loading} />
    </>
  );
}
