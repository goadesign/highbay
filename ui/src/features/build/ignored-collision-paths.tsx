// The ignored-path disclosure names local files without opening them.
import React, { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { Outcome } from "../../transport";
import type { IgnoredCollisionPage, Operations } from "../../types";
import { Button, FileReviewPager, FileReviewRows, LinkButton, useFocusOnRemoval, type ActionAvailability } from "../../ui";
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
  savedCount: number;
  observation: string;
  operation: "update" | "branch switch";
  request: WorkspaceRequest;
  // availability separates transient reconnects (keep focus, ignore clicks) and
  // lasting session unavailability from an active working-copy recheck.
  availability: ActionAvailability;
  paused: boolean;
  checking: boolean;
  returnFocusTo: React.RefObject<HTMLElement | null>;
}

const firstPathPage: PathPosition = { offset: 0 };

// IgnoredCollisionPaths opens the live labels admitted for the current
// review and returns focus to the review heading if the list goes away.
export function IgnoredCollisionPaths(props: IgnoredCollisionPathsProps) {
  const recoverFocus = useFocusOnRemoval(props.returnFocusTo);

  return <div className="build-copy-evidence-group" data-copy-review-disclosure=""
    ref={recoverFocus}><IgnoredPathDisclosure {...props} /></div>;
}

// IgnoredPathDisclosure reopens the first live page after each owner recheck
// and returns focus to the top range or retry link after trailing page turns.
function IgnoredPathDisclosure({
  targetID, reviewID, savedCount, observation, operation, request, availability, paused, checking,
}: IgnoredCollisionPathsProps) {
  const disclosureID = useId();
  const [expanded, setExpanded] = useState(false);
  const [selection, select] = useState({ observation, position: firstPathPage });
  const [read, setRead] = useState<PathPageRead>();
  const content = useRef<HTMLDivElement>(null);
  const retry = useRef<HTMLButtonElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  const topRange = useRef<HTMLParagraphElement>(null);
  const focusInList = useRef(false);
  const restoreReadFocus = useRef(false);
  const returnToTop = useRef(false);
  const returnOrigin = useRef<Element | null>(null);
  const position = selection.observation === observation ? selection.position : firstPathPage;
  const loaded = read?.position === position && read.observation === observation;
  const current = read?.observation === observation ? read.outcome : undefined;
  const displayedPosition = read?.observation === observation ? read.position : firstPathPage;
  const previous = displayedPosition.previous;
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
    if (owner === undefined || owner === null) return;
    const active = owner.activeElement;
    const lostFocus = (restoreReadFocus.current || focusInList.current) && active === owner.body;
    const movedOutside = active !== null && active !== owner.body &&
      active !== returnOrigin.current && !(content.current?.contains(active) ?? false);
    const shouldReturnTop = loaded && returnToTop.current && !movedOutside;
    if (shouldReturnTop) {
      const target = retry.current ?? topRange.current ?? status.current;
      target?.scrollIntoView?.({ block: "nearest" });
      target?.focus({ preventScroll: true });
      returnToTop.current = false;
      returnOrigin.current = null;
    } else if (lostFocus) {
      const target = retry.current ?? status.current ?? topRange.current;
      if (retry.current !== null) target?.scrollIntoView?.({ block: "nearest" });
      target?.focus({ preventScroll: true });
    }
    if (loaded) {
      returnToTop.current = false;
      returnOrigin.current = null;
    }
    restoreReadFocus.current = false;
  }, [loaded, read, observation]);

  function turnPage(nextPosition: PathPosition, fromTail: boolean) {
    returnToTop.current = fromTail;
    returnOrigin.current = fromTail ? (content.current?.ownerDocument.activeElement ?? null) : null;
    select({ observation, position: nextPosition });
  }

  const nextCursor = current?.ok ? current.result.next_cursor : undefined;
  const nextPosition: PathPosition | undefined = current?.ok && nextCursor !== undefined ? {
    offset: displayedPosition.offset + current.result.paths.length,
    cursor: nextCursor,
    previous: displayedPosition,
  } : undefined;
  const multiPage = previous !== undefined || nextPosition !== undefined;
  const pagerBusy = checking || fetching;

  return <>
    <LinkButton variant="text" aria-controls={disclosureID} aria-expanded={expanded}
      availability={availability} aria-disabled={checking || undefined}
      onClick={() => {
        if (!expanded) {
          returnToTop.current = false;
          returnOrigin.current = null;
          setRead(undefined);
          select({ observation, position: firstPathPage });
        }
        setExpanded(!expanded);
      }}>{expanded ? "Hide current ignored paths" : "Show current ignored paths"}</LinkButton>
    <div ref={content} id={disclosureID} className="build-copy-evidence-group build-copy-ignored-paths"
      hidden={!expanded} aria-busy={fetching || undefined}
      onFocus={() => { focusInList.current = true; }}
      onBlur={(event) => { focusInList.current = event.currentTarget.contains(event.relatedTarget); }}>
      {current === undefined ? <p ref={status} role="status" tabIndex={-1}>Loading current ignored paths…</p> : current.ok ? <>
        {current.result.total > 0 && current.result.total === savedCount ? (
          multiPage ? null : <p ref={status} className="highbay-visually-hidden" role="status" tabIndex={-1}>
            {current.result.total === 1 ? "1 current ignored path shown."
              : `${current.result.total} current ignored paths shown.`}
          </p>
        ) : <p ref={status} role="status" tabIndex={-1}>
          {changedIgnoredStatus(current.result.total, operation, paused)}
        </p>}
        {multiPage ? <FileReviewPager rangeRef={topRange}
          offset={displayedPosition.offset} shown={current.result.paths.length} total={current.result.total} unit="path"
          navigation={{
            busy: pagerBusy,
            availability,
            onPrevious: previous === undefined ? undefined : () => turnPage(previous, false),
            onNext: nextPosition === undefined ? undefined : () => turnPage(nextPosition, false),
          }} /> : null}
        {current.result.paths.length === 0 ? null : <FileReviewRows label="Ignored paths"
          files={current.result.paths.map((path) => ({ key: path, name: path }))} />}
        {nextPosition === undefined ? null : <div className="build-copy-paths-tail">
          <Button variant="secondary" availability={availability} aria-disabled={pagerBusy || undefined}
            onClick={() => turnPage(nextPosition, true)}>Next paths</Button>
        </div>}
      </> : <>
        <p role="status">{fetching ? "Loading current ignored paths…" : current.message}</p>
        <LinkButton ref={retry} variant="text" availability={availability} aria-disabled={pagerBusy || undefined}
          onClick={() => {
            returnToTop.current = false;
            returnOrigin.current = null;
            select({ observation, position: { offset: 0 } });
          }}>
          Reopen current paths
        </LinkButton>
      </>}
    </div>
  </>;
}

// changedIgnoredStatus reports a live count that differs from the saved review
// or dropped to zero, omitting Check again while the build is paused.
function changedIgnoredStatus(total: number, operation: IgnoredCollisionPathsProps["operation"], paused: boolean): string {
  const update = paused ? "" : " Check again to update the saved review.";
  if (total === 0) return `No ignored files block the ${operation} now.${update}`;
  const count = total === 1 ? `1 ignored file now blocks the ${operation}.`
    : `${total} ignored files now block the ${operation}.`;
  return count + update;
}
