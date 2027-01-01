// Validate opens one read-only comparison beside the merge decision. The
// owner can inspect changed paths and their exact proposed content in place.
import React, { useCallback, useContext, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { FileChangeDetail, MergeReview, MergeReviewFile, MergeReviewFiles } from "../../types";
import {
  Alert, Button, DetailPane, FileReviewPager, FileReviewRows, FileReviewVersions, TextInput, WorkspaceReloadContext,
  WorkspaceWriteButton,
} from "../../ui";
import type { WorkspaceRequest } from "../../workspace-route";
import type { VerdictReplyRecovery } from "../../workspace-verdict-actions";

// MergeReviewOffer names the run and destination already shown by Validate.
export interface MergeReviewOffer {
  runID: string;
  branch: string;
  head: string;
}

type Preparation =
  | { key: string; state: "loading" }
  | { key: string; state: "ready"; review: MergeReview }
  | { key: string; state: "recorded"; message: string }
  // conflict means Highbay can't merge this result as it is, so the person may
  // need its commits to merge with Git.
  | { key: string; state: "blocked"; message: string; conflict?: boolean };

// useMergeReview prepares only on a different offer or explicit refresh.
// Workspace polls that repeat the same run and branch leave the read alone.
// Preparing can save a comparison, so a page from an earlier build requests
// none: it keeps a review already prepared for the same offer, even across a
// reconnect, and otherwise says that Reload prepares it.
export function useMergeReview(request: WorkspaceRequest, offer: MergeReviewOffer | undefined, offline: boolean) {
  const runID = offer?.runID;
  const key = JSON.stringify([runID, offer?.branch, offer?.head]);
  const [attempt, setAttempt] = useState(0);
  const [preparation, setPreparation] = useState<Preparation>();
  const [fileCount, setFileCount] = useState<{ runID: string; reviewID: string; count: number }>();
  const current = preparation?.key === key ? preparation : undefined;
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const requiresReloadRef = useRef(requiresReload);
  requiresReloadRef.current = requiresReload;
  const reloadMessage = "Reload this page to prepare the merge comparison.";
  // A blocked comparison can only be prepared again after Reload.
  const needsReload = requiresReload && current?.state === "blocked";
  useEffect(() => {
    if (runID === undefined || offline) return;
    if (requiresReloadRef.current) {
      setPreparation((previous) => previous?.key === key && previous.state === "ready" ? previous
        : { key, state: "blocked", message: reloadMessage });
      return;
    }
    const controller = new AbortController();
    setPreparation({ key, state: "loading" });
    void request("prepare_merge_review", { run_id: runID }, controller.signal).then((response) => {
      if (controller.signal.aborted) return;
      setPreparation(response.ok ? { key, state: "ready", review: response.result }
        : response.body?.name === "merge_already_recorded" ? { key, state: "recorded", message: response.message }
          : { key, state: "blocked", message: response.message, conflict: response.body?.name === "merge_conflict" });
    });
    return () => controller.abort();
  }, [attempt, key, offline, request, runID]);

  // fileCount reads the comparison's changed-file total once the review is
  // ready, so the decision can name the destination and the count beside its
  // button. The count is keyed to the exact review (and run) it was read
  // for: a retry can prepare a different review under the same offer, and
  // that review must never show its predecessor's count. A stale read
  // invalidates the preparation like the pane's reads; any other refusal
  // simply leaves the count unshown.
  const readyKey = current?.state === "ready" ? current.key : undefined;
  const readyReviewID = current?.state === "ready" ? current.review.id : undefined;
  useEffect(() => {
    if (readyKey === undefined || readyReviewID === undefined || runID === undefined || offline) return;
    const controller = new AbortController();
    void request("list_merge_review_files", { run_id: runID, review_id: readyReviewID, offset: 0 }, controller.signal)
      .then((response) => {
        if (controller.signal.aborted) return;
        if (response.ok && response.result.total_count !== undefined) {
          setFileCount({ runID, reviewID: readyReviewID, count: response.result.total_count });
        } else if (!response.ok && response.body?.name === "stale_merge_review") {
          setPreparation((previous) => previous?.key === readyKey && previous.state === "ready" && previous.review.id === readyReviewID
            ? { key: readyKey, state: "blocked", message: "The merge comparison changed. Reopen Review changes." }
            : previous);
        }
      });
    return () => controller.abort();
  }, [offline, readyKey, readyReviewID, request, runID]);

  return {
    review: runID === undefined || offline || current?.state !== "ready" ? undefined : current.review,
    loading: runID !== undefined && !offline && (current === undefined || current.state === "loading"),
    recorded: current?.state === "recorded",
    fileCount: runID !== undefined && readyReviewID !== undefined && fileCount?.runID === runID &&
      fileCount?.reviewID === readyReviewID ? fileCount.count : undefined,
    needsReload,
    conflict: !offline && !needsReload && current?.state === "blocked" && current.conflict === true,
    message: needsReload ? reloadMessage
      : current?.state === "blocked" || current?.state === "recorded" ? current.message : undefined,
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
  replyRecovery?: VerdictReplyRecovery;
  // evidence says how to find the refused result's commits for a merge with Git.
  evidence?: React.ReactNode;
  onClose: () => void;
  onRefresh: () => void;
  onStale: () => void;
  opener?: HTMLElement;
}

// VerdictReplyNotice shows the saved-state check next to the action whose reply was lost.
export function VerdictReplyNotice({ kind, phase, message, checking, check }: VerdictReplyRecovery) {
  if (phase === "missing") return <p role="status">{message}</p>;
  const label = kind === "merge" ? "Check merge status" : "Check verification";
  return <Alert variant="warning">
    <p role="status">{message}</p>
    <Button variant="primary" data-verdict-reply-check={kind}
      busy={checking} busyLabel="Checking…" onClick={check}>{label}</Button>
  </Alert>;
}

const fileChanges: Record<MergeReviewFile["change"], string> = {
  added: "Added", modified: "Modified", deleted: "Deleted", type_changed: "Type changed",
};

// LoadedFiles keeps the visible page and the first page's exact count for the search.
interface LoadedFiles {
  query: string;
  offset: number;
  total: number;
  result: MergeReviewFiles;
}

// FileListing retains the last usable page while another window is read or retried.
interface FileListing {
  reviewID: string;
  query: string;
  offset: number;
  page?: LoadedFiles;
  loading: boolean;
  failure?: string;
}

// MergeReviewPane keeps file navigation in one pane. The owner requests a page
// only after opening the review, and Back restores the same visible list.
export function MergeReviewPane({
  runID, earlier, review, request, loading, message, replyRecovery, evidence, onClose, onRefresh, onStale, opener,
}: MergeReviewPaneProps) {
  const reviewID = review?.id;
  const [listing, setListing] = useState<FileListing>();
  const [queryDraft, setQueryDraft] = useState("");
  const current = listing?.reviewID === reviewID ? listing : undefined;
  const page = current?.page;
  const previousOffset = page?.result.previous_offset;
  const nextOffset = page?.result.next_offset;
  const [selection, setSelection] = useState<{ reviewID: MergeReview["id"]; file: MergeReviewFile }>();
  const selected = selection !== undefined && selection.reviewID === reviewID ? selection.file : undefined;
  const [detail, setDetail] = useState<FileChangeDetail>();
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<string>();
  const [fileAttempt, setFileAttempt] = useState(0);
  const listReading = useRef<AbortController | null>(null);
  const body = useRef<HTMLDivElement | null>(null);
  const back = useRef<HTMLButtonElement | null>(null);
  const search = useRef<HTMLInputElement>(null);
  const listHeading = useRef<HTMLHeadingElement | null>(null);
  const fileHeading = useRef<HTMLHeadingElement>(null);
  const preparationStatus = useRef<HTMLParagraphElement | null>(null);
  const fileOpener = useRef<HTMLElement | null>(null);
  const keepPaneFocus = useRef(false);
  const listPosition = useRef(0);
  const stale = useRef(onStale);
  stale.current = onStale;

  // A stale read removes the current list or file. Remember whether the
  // reader still had focus there when the reply arrived.
  const invalidateReview = useCallback(() => {
    keepPaneFocus.current = body.current?.contains(document.activeElement) === true;
    stale.current();
  }, []);

  const readPage = useCallback(async (query: string, offset: number, previous?: LoadedFiles) => {
    if (reviewID === undefined) return;
    listReading.current?.abort();
    const controller = new AbortController();
    listReading.current = controller;
    const reading = { reviewID, query, offset, page: previous, loading: true };
    setListing(reading);
    const response = await request("list_merge_review_files", {
      run_id: runID, review_id: reviewID, offset, query: query === "" ? undefined : query,
    }, controller.signal);
    if (controller.signal.aborted) return;
    if (!response.ok) {
      if (response.body?.name === "stale_merge_review") invalidateReview();
      else setListing({ ...reading, loading: false, failure: response.message });
      return;
    }
    const total = offset === 0 ? response.result.total_count : previous?.total;
    if (total === undefined) {
      setListing({ ...reading, loading: false, failure: "Highbay could not read the number of changed files." });
      return;
    }
    setListing({ ...reading, loading: false, page: { query, offset, total, result: response.result } });
    if (body.current !== null) body.current.scrollTop = 0;
  }, [invalidateReview, request, reviewID, runID]);

  useEffect(() => {
    setQueryDraft("");
    setSelection(undefined);
    setBusy(false);
    setFailure(undefined);
    if (reviewID !== undefined) void readPage("", 0);
    return () => listReading.current?.abort();
  }, [readPage, reviewID]);

  useEffect(() => {
    setDetail(undefined);
    if (reviewID === undefined || selected === undefined) return;
    const controller = new AbortController();
    setBusy(true);
    setFailure(undefined);
    void request("get_merge_review_file", { run_id: runID, review_id: reviewID, file: selected.file }, controller.signal)
      .then((response) => {
        if (controller.signal.aborted) return;
        setBusy(false);
        if (response.ok) setDetail(response.result);
        else if (response.body?.name === "stale_merge_review") invalidateReview();
        else setFailure(response.message);
      });
    return () => controller.abort();
  }, [fileAttempt, invalidateReview, request, reviewID, runID, selected]);

  useLayoutEffect(() => {
    if (selected !== undefined) {
      back.current?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = 0;
    } else if (fileOpener.current !== null) {
      const sameList = fileOpener.current.isConnected;
      const restore = sameList ? fileOpener.current : listHeading.current ?? preparationStatus.current;
      if (restore === null) return;
      if (sameList || document.activeElement === document.body) restore.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = sameList ? listPosition.current : 0;
      fileOpener.current = null;
    }
  }, [reviewID, selected]);

  // When Refresh or a stale reply removes the focused control, send focus
  // to the status, then to the list heading. Respect any focus move made
  // while the replacement is loading.
  useLayoutEffect(() => {
    if (!keepPaneFocus.current) return;
    const active = document.activeElement;
    const status = preparationStatus.current;
    if (active !== document.body && active !== status) {
      keepPaneFocus.current = false;
      return;
    }
    const target = status ?? listHeading.current;
    if (target === null) return;
    target.focus({ preventScroll: true });
    if (target === listHeading.current) keepPaneFocus.current = false;
  }, [loading, message, reviewID]);

  function openFile(key: string, opener: HTMLButtonElement) {
    const file = page?.result.files.find((item) => item.file === key);
    if (file === undefined || reviewID === undefined) return;
    fileOpener.current = opener;
    listPosition.current = body.current?.scrollTop ?? 0;
    setFailure(undefined);
    setDetail(undefined);
    setBusy(true);
    setSelection({ reviewID, file });
  }

  return (
    <DetailPane place="side" title="Review changes" returnTo={selected === undefined ? "Validate" : "files"}
      onClose={onClose} returnFocusTo={opener} bodyRef={body} sourcePositionKey={selected?.file}
      sub={review === undefined ? undefined : <>
        {earlier ? "Merge the last verified result into " : "Merge into "}
        <code>{review.destination.branch}</code> at <code>{review.destination.head_commit.slice(0, 8)}</code>
      </>}
      back={selected === undefined ? undefined : { ref: back, onClick: () => {
        setFailure(undefined);
        setBusy(false);
        setSelection(undefined);
      } }}>
      {replyRecovery === undefined ? null : <VerdictReplyNotice {...replyRecovery} />}
      {loading ? <p role="status" ref={preparationStatus} tabIndex={-1}>Preparing the merge comparison…</p> : null}
      {message === undefined ? null : (
        <>
          <p className="merge-review-status" data-refused={evidence !== undefined || undefined} role="status" ref={preparationStatus} tabIndex={-1}>{message}</p>
          <WorkspaceWriteButton variant="secondary" onClick={(event) => {
            keepPaneFocus.current = document.activeElement === event.currentTarget;
            onRefresh();
          }}>Refresh comparison</WorkspaceWriteButton>
          {evidence}
        </>
      )}
      {review === undefined ? null : (
        <div className="file-review-list" hidden={selected !== undefined}>
          <h3 ref={listHeading} tabIndex={-1}>Changed files</h3>
          <form className="workspace-actions merge-review-search" onSubmit={(event) => {
            event.preventDefault();
            void readPage(queryDraft, 0, page);
          }}>
            <TextInput ref={search} type="search" aria-label="Search changed paths" placeholder="Find a file" maxLength={512}
              value={queryDraft} onChange={(event) => setQueryDraft(event.target.value)} />
            <Button type="submit" variant="secondary">Search</Button>
          </form>
          {current === undefined || current.loading ? <p role="status">Reading changed files…</p> : null}
          {current?.failure === undefined ? null : <>
            <p role="alert">{current.failure}</p>
            <Button variant="secondary" onClick={(event) => {
              if (document.activeElement === event.currentTarget) search.current?.focus({ preventScroll: true });
              void readPage(current.query, current.offset, page);
            }}>Try again</Button>
          </>}
          {page === undefined ? null : page.total === 0 ? <>
            <p role="status">{page.query === "" ? "No files would change." : "No changed files match this search."}</p>
            {page.query === "" ? null : <Button variant="secondary" onClick={(event) => {
              if (document.activeElement === event.currentTarget) search.current?.focus({ preventScroll: true });
              setQueryDraft("");
                void readPage("", 0, page);
            }}>Clear search</Button>}
          </> : <>
            <FileReviewPager
              offset={page.offset} shown={page.result.files.length} total={page.total} matching={page.query !== ""}
              navigation={page.result.files.length === page.total ? undefined : {
                busy: current?.loading === true,
                onPrevious: previousOffset === undefined ? undefined : () => void readPage(page.query, previousOffset, page),
                onNext: nextOffset === undefined ? undefined : () => void readPage(page.query, nextOffset, page),
              }} />
            <FileReviewRows label="Changed files" disabled={current?.loading === true}
              files={page.result.files.map((file) => ({ key: file.file, name: file.name, status: fileChanges[file.change] }))}
              onOpen={openFile} />
          </>}
        </div>
      )}
      {selected === undefined || review === undefined ? null : (
        <section className="merge-review-file">
          <h3 ref={fileHeading} tabIndex={-1}><code>{selected.name}</code></h3>
          {busy ? <p role="status">Reading this file…</p> : null}
          {failure === undefined ? null : <>
            <p role="alert">{failure}</p>
            <Button variant="secondary" onClick={(event) => {
              if (document.activeElement === event.currentTarget) fileHeading.current?.focus({ preventScroll: true });
              setFileAttempt((attempt) => attempt + 1);
            }}>Try again</Button>
          </>}
          {detail === undefined ? null : <FileReviewVersions key={selected.file} detail={detail} name={selected.name} />}
        </section>
      )}
    </DetailPane>
  );
}
