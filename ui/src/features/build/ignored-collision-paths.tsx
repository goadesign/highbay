// The ignored-path disclosure names local files without opening them.
import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { Outcome } from "../../transport";
import type { IgnoredCollisionPage, Operations } from "../../types";
import { FileReviewPager, LinkButton } from "../../ui";
import type { WorkspaceRequest } from "../../workspace-route";

interface PathPosition {
  offset: number;
  cursor?: string;
  previous?: PathPosition;
}

interface PathPageRead {
  position: PathPosition;
  observation: string;
  outcome: Outcome<IgnoredCollisionPage>;
}

type IgnoredPathRequest = Operations["list_build_ignored_collision_paths"]["request"];

interface IgnoredCollisionPathsProps {
  targetID: IgnoredPathRequest["target_id"];
  reviewID: IgnoredPathRequest["review_id"];
  observation: string;
  request: WorkspaceRequest;
  busy: boolean;
  paused: boolean;
  checking: boolean;
  returnFocusTo: React.RefObject<HTMLElement | null>;
}

const firstPathPage: PathPosition = { offset: 0 };

// IgnoredCollisionPaths opens the live labels admitted for the current
// review and returns focus to the review heading if the list goes away.
export function IgnoredCollisionPaths(props: IgnoredCollisionPathsProps) {
  const { returnFocusTo } = props;
  const previousDisclosure = useRef<HTMLDivElement | null>(null);
  const trackDisclosure = useCallback((node: HTMLDivElement | null) => {
    const previous = previousDisclosure.current;
    previousDisclosure.current = node;
    if (node !== null || previous === null) return;
    const owner = previous.ownerDocument;
    if (previous.contains(owner.activeElement)) queueMicrotask(() => {
      if (owner.activeElement === owner.body) returnFocusTo.current?.focus({ preventScroll: true });
    });
  }, [returnFocusTo]);

  return <div className="build-copy-evidence-group" ref={trackDisclosure}><IgnoredPathDisclosure {...props} /></div>;
}

// IgnoredPathDisclosure reopens the first live page after each owner recheck.
function IgnoredPathDisclosure({
  targetID, reviewID, observation, request, busy, paused, checking,
}: IgnoredCollisionPathsProps) {
  const disclosureID = useId();
  const [expanded, setExpanded] = useState(false);
  const [selection, select] = useState({ observation, position: firstPathPage });
  const [read, setRead] = useState<PathPageRead>();
  const content = useRef<HTMLDivElement>(null);
  const retry = useRef<HTMLButtonElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  const focusInList = useRef(false);
  const restoreReadFocus = useRef(false);
  const position = selection.observation === observation ? selection.position : firstPathPage;
  const loaded = read?.position === position && read.observation === observation;
  const current = read?.observation === observation ? read.outcome : undefined;
  const previous = read?.position.previous;
  const fetching = expanded && !loaded;

  useEffect(() => {
    if (!expanded || checking) return;
    const controller = new AbortController();
    void request("list_build_ignored_collision_paths", {
      target_id: targetID, review_id: reviewID, cursor: position.cursor,
    }, controller.signal).then((outcome) => {
      if (controller.signal.aborted) return;
      const element = content.current;
      restoreReadFocus.current = element?.contains(element.ownerDocument.activeElement) ?? false;
      setRead({ position, observation, outcome });
    });
    return () => controller.abort();
  }, [expanded, checking, observation, position, request, reviewID, targetID]);

  useLayoutEffect(() => {
    const owner = content.current?.ownerDocument;
    if ((restoreReadFocus.current || focusInList.current) && owner?.activeElement === owner?.body) {
      (retry.current ?? status.current)?.focus({ preventScroll: true });
    }
    restoreReadFocus.current = false;
  }, [read, observation]);

  return <>
    <LinkButton variant="text" aria-controls={disclosureID} aria-expanded={expanded} disabled={busy}
      onClick={() => {
        if (!expanded) {
          setRead(undefined);
          select({ observation, position: firstPathPage });
        }
        setExpanded(!expanded);
      }}>{expanded ? "Hide current ignored paths" : "Show current ignored paths"}</LinkButton>
    <div ref={content} id={disclosureID} className="build-copy-evidence-group"
      hidden={!expanded} aria-busy={fetching || undefined}
      onFocus={() => { focusInList.current = true; }}
      onBlur={(event) => { focusInList.current = event.currentTarget.contains(event.relatedTarget); }}>
      {current === undefined ? <p ref={status} role="status" tabIndex={-1}>Loading current ignored paths…</p> : current.ok ? <>
        <p ref={status} role="status" tabIndex={-1}>
          {blockingPaths(current.result.total)}{paused ? "" : " Check again to update the saved review."}
        </p>
        {current.result.paths.length === 0 ? null : <IgnoredPathRows paths={current.result.paths} />}
        {current.result.total > 0 ? <FileReviewPager
          offset={read?.position.offset ?? 0} shown={current.result.paths.length} total={current.result.total} unit="path"
          navigation={previous === undefined && current.result.next_cursor === undefined ? undefined : {
            busy: busy || fetching,
            onPrevious: previous === undefined ? undefined : () => select({ observation, position: previous }),
            onNext: current.result.next_cursor === undefined ? undefined : () => select({ observation, position: {
              offset: position.offset + current.result.paths.length, cursor: current.result.next_cursor, previous: position,
            } }),
          }} /> : null}
      </> : <>
        <p role="status">{fetching ? "Loading current ignored paths…" : current.message}</p>
        <LinkButton ref={retry} variant="text" aria-disabled={busy || fetching || undefined}
          onClick={busy || fetching ? undefined : () => select({ observation, position: { offset: 0 } })}>
          Reopen current paths
        </LinkButton>
      </>}
    </div>
  </>;
}

// blockingPaths states how many ignored files block the switch now. The
// count comes from the live listing, which can differ from the saved review.
function blockingPaths(total: number): string {
  if (total === 0) return "No ignored files block the branch switch now.";
  return total === 1 ? "1 ignored file now blocks the branch switch."
    : `${total} ignored files now block the branch switch.`;
}

// IgnoredPathRows shows complete copy-relative labels even for siblings, so
// the owner can select one exact path without copying a parent directory.
function IgnoredPathRows({ paths }: { paths: readonly string[] }) {
  return <ul className="file-review-rows" aria-label="Ignored paths">
    {paths.map((path) => <li className="file-review-row" key={path}><code className="file-review-name">{path}</code></li>)}
  </ul>;
}
