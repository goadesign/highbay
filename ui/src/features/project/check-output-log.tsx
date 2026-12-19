// Read and share the currently loaded pages of a saved check log.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { Button, TextInput } from "../../ui";
import type { BaselineEvidence, BaselineOutputState } from "../../domain/adoption";
import { formatBytes } from "../../domain/attachments";

interface CheckOutputLogProps {
  output: BaselineOutputState;
  baseline?: BaselineEvidence;
  disabled: boolean;
  onLoadMore: () => void;
  onReadFullOutput: () => void;
}

export function CheckOutputLog({ output, baseline, disabled, onLoadMore, onReadFullOutput }: CheckOutputLogProps) {
  const { text, fromFailure, loading, error, capturedBytes, droppedBytes, nextCursor } = output;
  const missingLog = text === "" && error?.status === 404 &&
    (baseline?.state === "setup_failed" || baseline?.state === "interrupted");
  return (
    <>
      {baseline?.diagnostic === undefined ? null : (
        <div className="check-output-diagnostic">
          <h3>Recorded details</h3>
          <pre className="adoption-output-pre" tabIndex={0}>{baseline.diagnostic}</pre>
        </div>
      )}
      {fromFailure ? (
        <div className="adoption-actions">
          <Button variant="secondary" disabled={disabled} onClick={onReadFullOutput}>Read output from start</Button>
        </div>
      ) : null}
      {missingLog ? <p className="adoption-baseline-copy">No check log is available.</p> :
        error !== null ? <p className="workspace-error" role="alert">{error.message}</p> : null}
      {droppedBytes === 0 ? null : (
        <p className="adoption-output-meta">Output truncated. {formatBytes(droppedBytes)} omitted.</p>
      )}
      {loading && text === "" ? <p role="status">Loading check output…</p> :
        text !== "" ? <LoadedOutput text={text} complete={!fromFailure && nextCursor === undefined && error === null}
          capturedBytes={capturedBytes} loading={loading} /> :
          error === null ? <p className="adoption-baseline-copy">No output was captured for this check.</p> : null}
      {nextCursor === undefined ? null : (
        <div className="adoption-actions check-output-pagination">
          <Button variant="secondary" disabled={disabled || loading} onClick={onLoadMore}>
            {loading ? "Loading…" : "Load more output"}
          </Button>
        </div>
      )}
    </>
  );
}

// Search one exact literal in the loaded text without changing the log or
// reading other pages. A single highlight keeps even frequent matches cheap.
function LoadedOutput({ text, complete, capturedBytes, loading }: {
  text: string;
  complete: boolean;
  capturedBytes: number;
  loading: boolean;
}) {
  const [query, setQuery] = useState("");
  const [searchFrom, setSearchFrom] = useState(0);
  const [copyResult, setCopyResult] = useState<{ length: number; message: string }>();
  const scopeID = useId();
  const log = useRef<HTMLPreElement>(null);
  const highlight = useRef<HTMLElement>(null);
  const start = query === "" ? -1 : text.indexOf(query, searchFrom);
  const match = query !== "" && start === -1 ? text.indexOf(query) : start;

  useLayoutEffect(() => {
    const marker = highlight.current;
    if (log.current === null || marker === null) return;
    const reveal = () => revealLogMatch(marker);
    reveal();
    const observer = new ResizeObserver(() => {
      if (document.activeElement?.closest(".check-output-tools")) reveal();
    });
    observer.observe(log.current);
    return () => observer.disconnect();
  }, [match, query]);

  function nextMatch() {
    const next = text.indexOf(query, match + query.length);
    const destination = next < 0 ? text.indexOf(query) : next;
    if (destination === match && highlight.current !== null) {
      revealLogMatch(highlight.current);
    }
    setSearchFrom(destination);
  }

  async function copyLoadedOutput() {
    try {
      await navigator.clipboard.writeText(text);
      setCopyResult({ length: text.length, message: "Copied." });
    } catch {
      setCopyResult({ length: text.length, message: "Clipboard unavailable. Select and copy text from the log." });
    }
  }

  return (
    <>
      <p className="adoption-output-meta" id={scopeID}>
        {complete ? "Showing all captured output." : `Showing an excerpt of ${formatBytes(capturedBytes)} captured.`}
      </p>
      <div className="check-output-tools">
        <label>
          Find exact text
          <TextInput type="search" aria-describedby={scopeID} value={query} onChange={(event) => {
            setQuery(event.target.value);
            setSearchFrom(0);
          }} />
        </label>
        <Button variant="secondary" disabled={match < 0} onClick={nextMatch}>Next match</Button>
        <Button variant="secondary" aria-describedby={scopeID} disabled={loading} onClick={() => void copyLoadedOutput()}>Copy output</Button>
      </div>
      {query === "" || match >= 0 ? null : <p role="status" className="adoption-output-meta">No match in loaded output.</p>}
      {copyResult?.length !== text.length ? null : <p role="status" className="adoption-output-meta">{copyResult.message}</p>}
      <pre className="adoption-output-pre" tabIndex={0} ref={log}>
        {match < 0 ? text : <>{text.slice(0, match)}<mark ref={highlight}>{text.slice(match, match + query.length)}</mark>{text.slice(match + query.length)}</>}
      </pre>
    </>
  );
}

// Reveal the match inside the log and keep the log disclosure within the same
// visible detail pane when there is room for both.
function revealLogMatch(marker: HTMLElement) {
  marker.scrollIntoView({ block: "nearest", inline: "nearest" });
  const pane = marker.closest<HTMLElement>(".dp-body");
  const disclosure = pane?.querySelector(".check-output-actions");
  if (pane === null || disclosure === undefined || disclosure === null) return;
  const top = disclosure.getBoundingClientRect().top;
  const bottom = marker.getBoundingClientRect().bottom;
  if (bottom - top <= pane.clientHeight) {
    pane.scrollTop += Math.min(0, top - pane.getBoundingClientRect().top);
  }
}
