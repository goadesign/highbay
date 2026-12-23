// Validate opens one read-only comparison beside the merge decision. The
// owner can inspect changed paths and their exact proposed content in place.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { filePathGroups } from "../../domain/file-paths";
import type { FileChangeDetail, MergeReview, MergeReviewFile, MergeReviewFiles } from "../../types";
import { Button, DetailPane, FileComparison, FileVersion, LinkButton } from "../../ui";
import type { WorkspaceRequest } from "../../workspace-route";

// MergeReviewOffer names the run and destination already shown by Validate.
export interface MergeReviewOffer {
  runID: string;
  branch: string;
  head: string;
}

type Preparation =
  | { key: string; state: "loading" }
  | { key: string; state: "ready"; review: MergeReview }
  | { key: string; state: "blocked"; message: string };

// useMergeReview prepares only on a different offer or explicit refresh.
// Workspace polls that repeat the same run and branch leave the read alone.
export function useMergeReview(request: WorkspaceRequest, offer: MergeReviewOffer | undefined, offline: boolean) {
  const runID = offer?.runID;
  const key = JSON.stringify([runID, offer?.branch, offer?.head]);
  const [attempt, setAttempt] = useState(0);
  const [preparation, setPreparation] = useState<Preparation>();
  const current = preparation?.key === key ? preparation : undefined;
  useEffect(() => {
    if (runID === undefined || offline) return;
    const controller = new AbortController();
    setPreparation({ key, state: "loading" });
    void request("prepare_merge_review", { run_id: runID }, controller.signal).then((response) => {
      if (controller.signal.aborted) return;
      setPreparation(response.ok ? { key, state: "ready", review: response.result }
        : { key, state: "blocked", message: response.message });
    });
    return () => controller.abort();
  }, [attempt, key, offline, request, runID]);

  return {
    review: runID === undefined || offline || current?.state !== "ready" ? undefined : current.review,
    loading: runID !== undefined && !offline && (current === undefined || current.state === "loading"),
    message: current?.state === "blocked" ? current.message : undefined,
    refresh: () => {
      setPreparation({ key, state: "loading" });
      setAttempt((value) => value + 1);
    },
    invalidate: () => setPreparation((previous) => previous?.key === key
      ? { key, state: "blocked", message: "The merge comparison changed. Reopen Review changes." } : previous),
  };
}

interface MergeReviewPaneProps {
  runID: string;
  earlier: boolean;
  review?: MergeReview;
  request: WorkspaceRequest;
  loading: boolean;
  message?: string;
  onClose: () => void;
  onRefresh: () => void;
  onStale: () => void;
  opener?: HTMLElement;
}

const fileChanges: Record<MergeReviewFile["change"], string> = {
  added: "Added", modified: "Modified", deleted: "Deleted", type_changed: "Type changed",
};

// MergeReviewPane retains the selected path and restores focus and scroll
// when the owner returns to the list. Only visible selections fetch content.
export function MergeReviewPane({
  runID, earlier, review, request, loading, message, onClose, onRefresh, onStale, opener,
}: MergeReviewPaneProps) {
  const reviewID = review?.id;
  const firstPage = review?.paths;
  const [page, setPage] = useState<MergeReviewFiles>();
  const shownPage = page ?? firstPage;
  const nextOffset = shownPage?.next_offset;
  // A replacement comparison can change which paths are available to open.
  const [selection, setSelection] = useState<{ reviewID: MergeReview["id"]; file: MergeReviewFile }>();
  const selected = selection !== undefined && selection.reviewID === reviewID ? selection.file : undefined;
  const [detail, setDetail] = useState<FileChangeDetail>();
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<string>();
  const [showVersions, setShowVersions] = useState(false);
  const reading = useRef<AbortController | null>(null);
  const body = useRef<HTMLDivElement | null>(null);
  const back = useRef<HTMLButtonElement | null>(null);
  const listHeading = useRef<HTMLHeadingElement | null>(null);
  const fileOpener = useRef<HTMLElement | null>(null);
  const listPosition = useRef(0);
  const stale = useRef(onStale);
  stale.current = onStale;

  useEffect(() => {
    setPage(undefined);
    setBusy(false);
    setFailure(undefined);
    return () => reading.current?.abort();
  }, [runID, reviewID]);

  useEffect(() => {
    setDetail(undefined);
    if (reviewID === undefined || selected === undefined) return;
    const controller = new AbortController();
    setBusy(true);
    void request("get_merge_review_file", { run_id: runID, review_id: reviewID, file: selected.file }, controller.signal)
      .then((response) => {
        if (controller.signal.aborted) return;
        setBusy(false);
        if (response.ok) setDetail(response.result);
        else if (response.body?.name === "stale_merge_review") stale.current();
        else setFailure(response.message);
      });
    return () => controller.abort();
  }, [request, reviewID, runID, selected]);

  useLayoutEffect(() => {
    if (selected !== undefined) {
      back.current?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = 0;
    } else if (fileOpener.current !== null) {
      const sameList = fileOpener.current.isConnected;
      const restore = sameList ? fileOpener.current : listHeading.current;
      if (restore === null) return;
      if (sameList || document.activeElement === document.body) restore.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = sameList ? listPosition.current : 0;
      fileOpener.current = null;
    }
  }, [reviewID, selected]);

  async function loadMore(offset: number) {
    if (reviewID === undefined) return;
    const controller = new AbortController();
    reading.current = controller;
    setBusy(true);
    setFailure(undefined);
    const response = await request("list_merge_review_files", {
      run_id: runID, review_id: reviewID, offset,
    }, controller.signal);
    if (controller.signal.aborted) return;
    setBusy(false);
    if (response.ok) {
      setPage({
        ...response.result,
        files: [...(shownPage?.files ?? []), ...response.result.files],
      });
    } else if (response.body?.name === "stale_merge_review") stale.current();
    else setFailure(response.message);
  }

  return (
    <DetailPane place="side" title="Review changes" returnTo={selected === undefined ? "Validate" : "files"}
      onClose={onClose} returnFocusTo={opener} bodyRef={body}
      sub={review === undefined ? undefined : <>
        {earlier ? "Last verified result into " : "Changes into "}
        <code>{review.destination.branch}</code> at <code>{review.destination.head_commit.slice(0, 8)}</code>
      </>}
      back={selected === undefined ? undefined : { ref: back, onClick: () => {
        setFailure(undefined);
        setBusy(false);
        setSelection(undefined);
      } }}>
      {loading ? <p role="status">Preparing the merge comparison…</p> : null}
      {message === undefined ? null : (
        <>
          <p role="status">{message}</p>
          <Button variant="secondary" onClick={onRefresh}>Refresh comparison</Button>
        </>
      )}
      {review === undefined ? null : (
        <div hidden={selected !== undefined}>
          <h3 ref={listHeading} tabIndex={-1}>Changed files</h3>
          {shownPage?.files.length === 0 ? <p>No files would change.</p> : (
            <ul className="merge-review-paths">
              {Array.from(filePathGroups(shownPage?.files ?? [], (entry) => entry.name)).flatMap(([directory, entries]) => {
                const grouped = directory !== "" && entries.length > 1;
                return [
                  grouped ? <li className="merge-review-directory" key={directory}><code>{directory}</code></li> : null,
                  ...entries.map((entry) => (
                    <li className="merge-review-path" key={entry.file}>
                      <LinkButton variant="text" aria-label={`Open ${entry.name}`} disabled={busy}
                        onClick={(event) => {
                          fileOpener.current = event.currentTarget;
                          listPosition.current = body.current?.scrollTop ?? 0;
                          setFailure(undefined);
                          setShowVersions(false);
                          setSelection({ reviewID: review.id, file: entry });
                        }}>
                        <code>{grouped ? entry.name.slice(directory.length) : entry.name}</code>
                      </LinkButton>
                      <span>{fileChanges[entry.change]}</span>
                    </li>
                  )),
                ];
              })}
            </ul>
          )}
          {nextOffset === undefined ? null : (
            <Button variant="secondary" disabled={busy} onClick={() => void loadMore(nextOffset)}>
              Load more files
            </Button>
          )}
        </div>
      )}
      {selected === undefined || review === undefined ? null : (
        <section className="merge-review-file">
          <h3><code>{selected.name}</code></h3>
          {detail === undefined ? null : (
            <>
              <FileComparison label="Proposed change" patch={detail.patch} />
              <Button variant="secondary" aria-expanded={showVersions} onClick={() => setShowVersions((value) => !value)}>
                {showVersions ? "Hide file versions" : "Show before and after"}
              </Button>
              {showVersions ? (
                <>
                  <section><h4>Before merge</h4>
                    <FileVersion name={selected.name} version={detail.before} absent="This file is added by the merge." />
                  </section>
                  <section><h4>After merge</h4>
                    <FileVersion name={selected.name} version={detail.after} absent="This file is removed by the merge." />
                  </section>
                </>
              ) : null}
            </>
          )}
        </section>
      )}
      {review !== undefined && busy ? <p role="status">{selected === undefined ? "Reading more files…" : "Reading this file…"}</p> : null}
      {failure === undefined ? null : <p role="status">{failure}</p>}
    </DetailPane>
  );
}
