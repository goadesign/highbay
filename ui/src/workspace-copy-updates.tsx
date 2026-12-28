// Work and Build expose the same saved working copy reviews, including setup
// holds and interrupted branch updates that outlive the build that started them.
// The page shows one review of an update at a time, opened from that update's
// notice, and keeps it open while the stage behind it changes.
import React, { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type {
  BrowserSession, FileChangeDetail, ResolveWorkingCopyUpdateRequest, WorkingCopyPreparation,
  WorkingCopyReconciliation, WorkingCopyUpdate, WorkingCopyUpdateFile, WorkingCopyUpdateReview, WorkspaceOverview,
} from "./types";
import {
  Button, CopyRecoveryDialog, DetailPane, ExternalBranchRecoveryLink, FileReviewPager, FileReviewRows,
  FileReviewVersions, LinkButton, ModalDialog, WorkspaceReloadContext, WorkspaceWriteButton, canFocusCopyRecovery,
  useFocusOnRemoval, workspaceWriteAvailability, writeClipboardText,
} from "./ui";
import type { SetAsideSelection } from "./features/build/set-aside-dialog";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "./workspace-route";

// OpenBuildExit pairs the direct Set aside action for the open build's first
// request with its current workspace action availability. setAside is the
// action open confirms, which the confirmation checks while it is open. open
// shows that confirmation for the review of the working copy update it
// names; withdraw ends the offer of a confirmation that review opened.
export interface OpenBuildExit {
  title: string;
  hasDependentChanges: boolean;
  availability: WorkspaceActionAvailability;
  setAside: SetAsideSelection;
  open: (update: string) => void;
  withdraw: (update: string) => void;
}

// openBuildExit is the direct Set aside for the open build's first included
// request, which a working copy review offers while the build waits on it.
// A request without its Set aside (its title is unread) or a build whose
// verification can't be read offers none.
export function openBuildExit(
  workspace: WorkspaceOverview, first: SetAsideSelection | undefined, availability: WorkspaceActionAvailability,
  select: (selection: SetAsideSelection, update: string) => void, withdraw: (update: string) => void,
): OpenBuildExit | undefined {
  if (workspace.open_build?.target_progress?.phase === "verification_unreadable" || first?.kind !== "included") return undefined;
  return {
    title: first.title, hasDependentChanges: first.hasDependentChanges, availability, setAside: first,
    open: (update) => select(first, update), withdraw,
  };
}

interface CopyUpdateActions {
  // availability is the workspace's action availability. While the workspace
  // reconnects, every review action keeps its place and focus and waits.
  availability: WorkspaceActionAvailability;
  request: WorkspaceRequest;
  onRefresh: () => void;
}

interface SelectedCopyFile {
  file: WorkingCopyUpdateFile;
  diffLabel: "Recorded update" | "Staged change";
}

const copyUpdateActions: Partial<Record<WorkingCopyUpdateReview["status"], {
  resolution: ResolveWorkingCopyUpdateRequest["resolution"];
  label: string;
}>> = {
  ready_to_finish: { resolution: "finish", label: "Finish update" },
  ready_to_restore: { resolution: "restore", label: "Restore previous files" },
  ready_to_release: { resolution: "release", label: "Release working copy" },
  ready_to_release_report_again: { resolution: "release", label: "Release working copy" },
  ready_to_release_moved: { resolution: "release", label: "Release working copy" },
  ready_to_release_deleted: { resolution: "release_deleted", label: "Stop waiting for missing copy" },
};

const retryRestoreLabel = "Create new copy";

// OpenCopyUpdateReview opens the page's review of one working copy update.
// opener is the control the person used, which gets focus back on close.
export type OpenCopyUpdateReview = (updateID: string, opener: HTMLElement) => void;

// CopyUpdateScope is where the person opened a review: the app's count of
// the addresses they moved to, and the session that read the workspace.
export interface CopyUpdateScope {
  visit: number;
  session: BrowserSession;
}

// CopyUpdateReviews owns the one working copy review the page shows, above
// the stage it renders. Notices in any stage open it by update ID, so the
// review keeps its page, its place and the file the person opened while the
// update exists and the person stays where they opened it, even when the
// build ends and the stage behind the review changes. Moving to another
// address, a new session or the update's resolution closes it.
export function CopyUpdateReviews({ workspace, scope, endOpenBuild, children, ...actions }: CopyUpdateActions & {
  workspace: WorkspaceOverview;
  scope: CopyUpdateScope;
  endOpenBuild?: OpenBuildExit;
  children: (openReview: OpenCopyUpdateReview) => React.ReactNode;
}) {
  const { visit, session } = scope;
  const [shown, setShown] = useState<{ updateID: string; opener: HTMLElement } & CopyUpdateScope>();
  // A resolved update leaves the workspace, and its review closes with it.
  // Update IDs are never reused.
  const update = shown === undefined || shown.visit !== visit || shown.session !== session ? undefined
    : workspace.working_copy_updates.find(({ id }) => id === shown.updateID);
  const openReview = useCallback<OpenCopyUpdateReview>(
    (updateID, opener) => setShown({ updateID, opener, visit, session }), [visit, session]);
  const target = workspace.open_build?.target_progress;
  const buildState = `${workspace.open_build?.started_at ?? ""} ${target?.target.id ?? ""} ${target?.paused ?? false} ${target?.setup.progress.state ?? ""}`;
  const { onRefresh, ...reviewActions } = actions;
  // Each opening is its own object. A resolution that settles after the
  // person closed this review closes nothing they opened since, even the same
  // update opened again; the workspace read after it still runs.
  const opening = shown;
  return (
    <>
      {children(openReview)}
      {opening === undefined || update === undefined ? null : (
        <CopyUpdateReview key={update.id} update={update} buildState={buildState} endOpenBuild={endOpenBuild}
          returnFocusTo={opening.opener} onClose={() => setShown(undefined)}
          onResolved={() => {
            setShown((now) => now === opening ? undefined : now);
            onRefresh();
          }} {...reviewActions} />
      )}
    </>
  );
}

// WorkspaceCopyUpdates shows a notice for each held update, whose button
// opens the stage's review of it.
export function WorkspaceCopyUpdates({ updates, withinDetail, availability, onOpenReview }: {
  updates: readonly WorkingCopyUpdate[];
  withinDetail?: boolean;
  availability: WorkspaceActionAvailability;
  onOpenReview: OpenCopyUpdateReview;
}) {
  return updates.map((update) => (
    <CopyUpdateNotice key={update.id} update={update} withinDetail={withinDetail}
      availability={availability} onOpenReview={onOpenReview} />
  ));
}

function CopyUpdateNotice({ update, withinDetail, availability, onOpenReview }: {
  update: WorkingCopyUpdate;
  withinDetail?: boolean;
  availability: WorkspaceActionAvailability;
  onOpenReview: OpenCopyUpdateReview;
}) {
  const [wasInterrupted, setInterrupted] = useState(!update.busy);
  const workspaceView = useRef<HTMLElement>(null);
  const recoverFocus = useFocusOnRemoval(workspaceView);
  const noticeRef = useCallback((node: HTMLElement | null) => {
    workspaceView.current = node?.ownerDocument.getElementById("highbay-workspace-view") ?? null;
    return recoverFocus(node);
  }, [recoverFocus]);
  const headingID = `copy-update-title-${update.id}`;
  const Heading = withinDetail ? "h3" : "h2";
  const title = update.subject.kind === "missing_setup_copy"
    ? "Build setup needs a working copy review"
    : "Working copy update interrupted";
  useEffect(() => {
    if (!update.busy) setInterrupted(true);
  }, [update.busy]);
  if (update.busy && !wasInterrupted) return null;
  return (
    <section ref={noticeRef} className="adoption-card" data-placement={withinDetail ? "below" : undefined}
      aria-labelledby={headingID}>
      <div className="adoption-title">
        <Heading id={headingID}>{title}</Heading>
        {withinDetail ? null : <p>{roleName(update)} · <code>{update.folder}</code></p>}
      </div>
      <div className="adoption-actions">
        <Button id={reviewOpenerID(update.id)} variant="secondary" availability={availability}
          onClick={(event) => onOpenReview(update.id, event.currentTarget)}>
          Review working copy
        </Button>
      </div>
    </section>
  );
}

function CopyUpdateReview({
  update, buildState, endOpenBuild, availability, request, returnFocusTo, onClose, onResolved,
}: Omit<CopyUpdateActions, "onRefresh"> & {
    update: WorkingCopyUpdate;
    buildState: string;
    endOpenBuild?: OpenBuildExit;
    returnFocusTo: HTMLElement;
    onClose: () => void;
    onResolved: () => void;
  }) {
  const [page, setPage] = useState<string>();
  const [stagedPage, setStagedPage] = useState<string>();
  const [reload, setReload] = useState(0);
  const [loaded, setLoaded] = useState<{
    page: string | undefined;
    stagedPage: string | undefined;
    read: number;
    buildState: string;
    result: WorkingCopyUpdateReview;
  }>();
  const [error, setError] = useState<string>();
  const [resolving, setResolving] = useState(false);
  // Each confirmation keeps the review read that offered it; its choice is
  // sent with that read's review version.
  const [confirmRestoration, setConfirmRestoration] = useState<{
    review: WorkingCopyUpdateReview;
    previous: WorkingCopyPreparation | undefined;
  }>();
  const [confirmResolution, setConfirmResolution] = useState<{
    resolution: ResolveWorkingCopyUpdateRequest["resolution"];
    label: string;
    review: WorkingCopyUpdateReview;
    reportAgain: boolean;
    previous: WorkingCopyPreparation | undefined;
  }>();
  const [confirmReleaseDeleted, setConfirmReleaseDeleted] = useState<{
    review: WorkingCopyUpdateReview;
    previous: WorkingCopyPreparation | undefined;
  }>();
  const [copyFolder, setCopyFolder] = useState<
    | { target: "destination" | "previous"; kind: "copied" | "failed"; folder: string }
    | { target: "destination" | "previous"; kind: "manual"; folder: string; label: string; opener: HTMLButtonElement }
  >();
  const copyAttempt = useRef(0);
  const cancelRestoration = useRef<HTMLButtonElement>(null);
  const cancelResolution = useRef<HTMLButtonElement>(null);
  const cancelReleaseDeleted = useRef<HTMLButtonElement>(null);
  const [selected, setSelected] = useState<SelectedCopyFile>();
  const heading = useRef<HTMLHeadingElement>(null);
  const paneBody = useRef<HTMLDivElement>(null);
  const fileBack = useRef<HTMLButtonElement>(null);
  const fileReturn = useRef<{ opener: HTMLButtonElement; top: number }>(undefined);

  const pageLoading = loaded === undefined || loaded.page !== page || loaded.stagedPage !== stagedPage ||
    loaded.read !== reload;
  const loading = pageLoading || loaded.buildState !== buildState;
  // The status and its action hold only for the build state they were read
  // in. The file lists come from the last read: the update's recorded commits
  // and the staged changes Git held then, neither of which a build change
  // touches. So the lists, their pages and the reader's place stay while the
  // review reads its status again.
  const review = loaded?.buildState === buildState ? loaded.result : undefined;
  const listed = loaded?.result;
  const action = review === undefined ? undefined : copyUpdateActions[review.status];
  const setupSource = listed?.setup_source;
  const previousPreparation = review?.previous_preparation;
  const previousFolder = previousPreparation?.folder;
  const activeDestinationCopy = copyFolder?.target === "destination" && copyFolder.folder === update.folder
    ? copyFolder : undefined;
  const activePreviousCopy = previousFolder !== undefined &&
    copyFolder?.target === "previous" && copyFolder.folder === previousFolder
    ? copyFolder : undefined;
  const copyRecovery = activeDestinationCopy?.kind === "manual" ? activeDestinationCopy
    : activePreviousCopy?.kind === "manual" ? activePreviousCopy : undefined;
  const canRestoreMissing = review?.status === "ready_to_recreate" && setupSource !== undefined;
  const canRetryRestoration = canRestoreMissing && previousPreparation !== undefined;
  const showBuildExit = review?.status === "registration_gone" ||
    (review?.status === "needs_reconciliation" &&
      (review.reconciliation?.reason === "other_branch" ||
        review.reconciliation?.reason === "later_commits" ||
        review.reconciliation?.reason === "unrelated_commits" ||
        review.reconciliation?.reason === "different_report"));
  const exitForReview = showBuildExit ? endOpenBuild : undefined;
  // The Set aside confirmation this review opens ends with the read that
  // offered it too: once the review reads its update again, stops offering
  // the exit, or closes, as when the update is resolved in another tab, that
  // confirmation offers only Close.
  const withdrawExit = exitForReview?.withdraw;
  useEffect(() => {
    if (withdrawExit === undefined) return;
    const id = update.id;
    return () => withdrawExit(id);
  }, [withdrawExit, review, update.id]);
  // A confirmation ends with the read that offered it: Check again or a build
  // change replaces that read and closes the confirmation for good, so the
  // owner confirms only what they read. One whose choice is already on its way
  // stays open until the reply settles.
  if (!resolving) {
    if (confirmRestoration !== undefined && confirmRestoration.review !== review) setConfirmRestoration(undefined);
    if (confirmResolution !== undefined && confirmResolution.review !== review) setConfirmResolution(undefined);
    if (confirmReleaseDeleted !== undefined && confirmReleaseDeleted.review !== review) setConfirmReleaseDeleted(undefined);
  }
  const restorationOpen = confirmRestoration !== undefined;
  const resolutionConfirmOpen = confirmResolution !== undefined;
  const releaseDeletedOpen = confirmReleaseDeleted !== undefined;
  const effectID = `copy-update-effect-${update.id}`;
  const busy = (loading && error === undefined) || resolving;
  // File links and pagers share ActionAvailability so a transient reconnect
  // keeps focus and ignores clicks, while page loads, in-flight resolutions,
  // and lasting unavailability disable them natively.
  const filesBusy = (pageLoading && error === undefined) || resolving;
  // The notice that opened the review may have left with its build. Closing
  // then returns focus to the notice now shown for the same update, or to
  // the workspace. DetailPane reads this when the review closes.
  const currentOpener = useMemo(() => ({
    get current(): HTMLElement | null {
      return document.getElementById(reviewOpenerID(update.id)) ?? document.getElementById("highbay-workspace-view");
    },
  }), [update.id]);
  const restoreLabel = canRestoreMissing
    ? (previousPreparation === undefined ? "Recreate copy" : retryRestoreLabel)
    : undefined;
  // writes says the click sends the change itself. Otherwise it opens a
  // confirmation, which a page from an earlier build still opens: the dialog
  // explains Reload and its confirm waits for it.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const primaryAction: { label: string; writes: boolean; onClick: () => void } | undefined =
    review === undefined || (error !== undefined && loading) ? undefined
    : canRestoreMissing && restoreLabel !== undefined ? {
      label: restoreLabel,
      writes: false,
      onClick: () => setConfirmRestoration({ review, previous: previousPreparation }),
    }
    : action !== undefined ? {
      label: action.label,
      writes: action.resolution !== "release_deleted" && previousPreparation === undefined,
      onClick: () => {
        if (action.resolution === "release_deleted") {
          setConfirmReleaseDeleted({ review, previous: previousPreparation });
        } else if (previousPreparation !== undefined) {
          setConfirmResolution({
            resolution: action.resolution,
            label: action.label,
            review,
            reportAgain: review.status === "ready_to_release_report_again",
            previous: previousPreparation,
          });
        } else {
          void resolve(action.resolution, review.review_version);
        }
      },
    }
    : undefined;

  useEffect(() => {
    const controller = new AbortController();
    void request("get_working_copy_update", {
      update_id: update.id,
      ...(page === undefined ? {} : { page }),
      ...(stagedPage === undefined ? {} : { staged_page: stagedPage }),
    }, controller.signal).then((answer) => {
      if (controller.signal.aborted) return;
      if (answer.ok) {
        setLoaded({ page, stagedPage, read: reload, buildState, result: answer.result });
      } else {
        setError(answer.message);
      }
    });
    return () => controller.abort();
  }, [buildState, page, reload, request, stagedPage, update.id]);

  useLayoutEffect(() => {
    if (selected !== undefined) {
      heading.current?.focus({ preventScroll: true });
      if (paneBody.current !== null) paneBody.current.scrollTop = 0;
      return;
    }
    const position = fileReturn.current;
    if (position === undefined) return;
    fileReturn.current = undefined;
    if (paneBody.current !== null) paneBody.current.scrollTop = position.top;
    if (position.opener.isConnected) position.opener.focus({ preventScroll: true });
    else heading.current?.focus({ preventScroll: true });
  }, [selected]);

  function openFile(
    files: WorkingCopyUpdateFile[] | undefined,
    diffLabel: SelectedCopyFile["diffLabel"],
    key: string,
    opener: HTMLButtonElement,
  ) {
    const file = files?.find((entry) => entry.key === key);
    if (file === undefined) return;
    fileReturn.current = { opener, top: paneBody.current?.scrollTop ?? 0 };
    setSelected({ file, diffLabel });
  }

  function changeComparisonPage(nextPage: string | undefined) {
    setError(undefined);
    setPage(nextPage);
  }

  function changeStagedPage(nextPage: string | undefined) {
    setError(undefined);
    setStagedPage(nextPage);
  }

  function checkAgain() {
    setError(undefined);
    setPage(undefined);
    setStagedPage(undefined);
    setReload((n) => n + 1);
  }

  async function copyFolderPath(
    target: "destination" | "previous",
    label: string,
    value: string,
    opener: HTMLButtonElement,
  ) {
    const attempt = ++copyAttempt.current;
    const previousFocus = opener.ownerDocument.activeElement;
    setCopyFolder(undefined);
    const copied = await writeClipboardText(value);
    if (attempt !== copyAttempt.current || !opener.isConnected) return;
    if (copied) setCopyFolder({ target, kind: "copied", folder: value });
    else if (canFocusCopyRecovery(opener, previousFocus)) setCopyFolder({ target, kind: "manual", folder: value, label, opener });
    else setCopyFolder({ target, kind: "failed", folder: value });
  }

  async function resolve(
    resolution: ResolveWorkingCopyUpdateRequest["resolution"],
    reviewVersion: string,
  ) {
    setResolving(true);
    setError(undefined);
    const answer = await request("resolve_working_copy_update", {
      update_id: update.id,
      resolution,
      review_version: reviewVersion,
    });
    setResolving(false);
    setConfirmResolution(undefined);
    setConfirmReleaseDeleted(undefined);
    if (answer.ok) {
      onResolved();
    } else {
      setError(answer.message);
      setPage(undefined);
      setStagedPage(undefined);
      setReload((n) => n + 1);
    }
  }

  async function restoreMissing(reviewVersion: string) {
    setResolving(true);
    setError(undefined);
    const answer = await request("restore_missing_working_copy", {
      update_id: update.id,
      review_version: reviewVersion,
    });
    setResolving(false);
    setConfirmRestoration(undefined);
    if (answer.ok && answer.result.outcome === "released") {
      onResolved();
    } else {
      if (!answer.ok) setError(answer.message);
      setPage(undefined);
      setStagedPage(undefined);
      setReload((n) => n + 1);
    }
  }

  const role = roleName(update);
  const paneSubtitle = selected !== undefined ? undefined
    : update.subject.kind === "branch_update" ? <>{role} · <code>{update.subject.branch}</code></>
    : setupSource?.branch !== undefined ? <>{role} · <code>{setupSource.branch}</code></>
    : setupSource !== undefined ? <>{role} · Detached commit <code>{setupSource.commit.slice(0, 12)}</code></>
    : role;

  const reconciliationPaths = review?.status === "needs_reconciliation" ? (review.reconciliation?.paths ?? []) : [];
  const showSetupSourceSection = setupSource !== undefined &&
    (listed?.status === "ready_to_recreate" || setupSource.staged_edits);
  const listedStagedNames = new Set(setupSource?.files.map((item) => item.name) ?? []);
  const unshownReconciliationPath = reconciliationPaths.find((path) =>
    !(review?.reconciliation?.reason === "changed_files" && showSetupSourceSection && listedStagedNames.has(path)));
  const reconciliationPathLabel = review?.reconciliation?.reason === "ignored_files"
    ? "Ignored path (inspect in the folder):"
    : review?.reconciliation?.reason === "unchecked_files"
      ? "Unchecked path (inspect in the folder):"
      : showSetupSourceSection
        ? "Other changed path (inspect in the folder):"
        : "Changed path (inspect in the folder):";

  return (
    <DetailPane place="side" title={selected?.file.name ?? "Review working copy"}
      returnTo={selected === undefined ? "the working copy update" : "the working copy review"}
      sub={paneSubtitle}
      readingHeader={selected === undefined ? undefined : {}}
      headingRef={heading} bodyRef={paneBody} back={selected === undefined ? undefined : {
        onClick: () => setSelected(undefined), ref: fileBack, text: "Back to affected files",
      }}
      returnFocusTo={returnFocusTo} fallbackFocusTo={currentOpener} onClose={onClose}>
      <div className="file-review-list" hidden={selected !== undefined}>
        <section className="file-review-list" aria-label="Working copy status">
          <p>Destination folder:<br />
            <code className="change-file-text">{update.folder}</code><br />
            <LinkButton variant="text" onClick={(event) => void copyFolderPath(
              "destination", "Destination folder", update.folder, event.currentTarget,
            )}>
              Copy destination path
            </LinkButton></p>
          {activeDestinationCopy?.kind === "copied" ? <p role="status">Copied destination path.</p>
            : activeDestinationCopy?.kind === "failed" ? <p role="status">Couldn’t copy destination path. Try again.</p>
            : null}
          {review === undefined
            ? error === undefined ? <p role="status">Checking the working copy…</p> : null
            : <>
              <p id={effectID}>{copyUpdateEffect(review, update, exitForReview)}</p>
              {review.status === "branch_in_use" ? <p><ExternalBranchRecoveryLink /></p> : null}
              {unshownReconciliationPath === undefined ? null : (
                <p>{reconciliationPathLabel}<br />
                  <code className="change-file-text">{unshownReconciliationPath}</code></p>
              )}
              {previousPreparation === undefined ? null : previousFolder === undefined
                ? <p>{canRetryRestoration
                  ? "Highbay couldn’t locate a folder for that stopped attempt."
                  : "Highbay couldn’t locate a folder for that attempt."}</p>
                : <p>{canRetryRestoration
                  ? "Earlier stopped attempt (left in place):"
                  : "Folder matching the stopped attempt’s name:"}<br />
                  <code className="change-file-text">{previousFolder}</code><br />
                  <LinkButton variant="text" onClick={(event) => void copyFolderPath(
                    "previous", "Stopped attempt folder", previousFolder, event.currentTarget,
                  )}>
                    Copy stopped attempt path
                  </LinkButton></p>}
              {activePreviousCopy?.kind === "copied" ? <p role="status">Copied stopped attempt path.</p>
                : activePreviousCopy?.kind === "failed" ? <p role="status">Couldn’t copy stopped attempt path. Try again.</p>
                : null}
            </>}
          {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
          <div className="adoption-actions">
            {exitForReview !== undefined ? (
              <>
                <Button variant="primary" availability={exitForReview.availability}
                  aria-describedby={effectID} onClick={() => exitForReview.open(update.id)}>
                  Set aside…
                </Button>
                <Button variant="secondary" availability={availability} busy={busy} onClick={checkAgain}>Check again</Button>
              </>
            ) : (
              <>
                {primaryAction !== undefined ? (
                  <Button variant="primary" busy={busy} aria-describedby={effectID} onClick={primaryAction.onClick}
                    availability={primaryAction.writes ? workspaceWriteAvailability(availability, requiresReload) : availability}>
                    {primaryAction.label}
                  </Button>
                ) : null}
                {primaryAction === undefined || canRestoreMissing ? (
                  <Button variant="secondary" availability={availability} busy={busy} onClick={checkAgain}>Check again</Button>
                ) : null}
              </>
            )}
          </div>
        </section>
        {!showSetupSourceSection || setupSource === undefined ? null : (
          <section className="file-review-list" aria-labelledby={`copy-update-staged-${update.id}`}>
            <h3 id={`copy-update-staged-${update.id}`}>Staged changes in Git now</h3>
            <p>{setupSource.branch !== undefined
              ? <>Branch <code>{setupSource.branch}</code> at <code>{setupSource.commit.slice(0, 12)}</code></>
              : <>Detached commit <code>{setupSource.commit.slice(0, 12)}</code></>}</p>
            {setupSource.total_paths === 0 ? <p>Git has no staged file differences from this commit.</p>
              : <>
                <FileReviewPager offset={setupSource.offset} shown={setupSource.files.length}
                  total={setupSource.total_paths}
                  navigation={setupSource.total_paths <= setupSource.files.length ? undefined : {
                    busy,
                    availability,
                    onPrevious: setupSource.previous_page === undefined ? undefined
                      : () => changeStagedPage(setupSource.previous_page),
                    onNext: setupSource.next_page === undefined ? undefined
                      : () => changeStagedPage(setupSource.next_page),
                  }} />
                <FileReviewRows label="Staged files in Git now" files={setupSource.files}
                  disabled={filesBusy} availability={availability}
                  onOpen={(key, opener) => openFile(setupSource.files, "Staged change", key, opener)} />
              </>}
          </section>
        )}
        {listed === undefined || update.subject.kind !== "branch_update" ? null : (
          <section className="file-review-list" aria-labelledby={`copy-update-files-${update.id}`}>
            <h3 id={`copy-update-files-${update.id}`}>Files affected by this update</h3>
            {!listed.comparison_available ? <p>A recorded Git commit is unavailable. The file comparison can’t be opened.</p>
              : listed.total_paths === 0 ? <p>The recorded commits have the same files.</p>
              : <>
                <FileReviewPager offset={listed.offset} shown={listed.files.length} total={listed.total_paths}
                  navigation={listed.total_paths <= listed.files.length ? undefined : {
                    busy,
                    availability,
                    onPrevious: listed.previous_page === undefined ? undefined
                      : () => changeComparisonPage(listed.previous_page),
                    onNext: listed.next_page === undefined ? undefined
                      : () => changeComparisonPage(listed.next_page),
                  }} />
                <FileReviewRows label="Affected tracked files" files={listed.files}
                  disabled={filesBusy} availability={availability}
                  onOpen={(key, opener) => openFile(listed.files, "Recorded update", key, opener)} />
              </>}
          </section>
        )}
      </div>
      {selected === undefined ? null : <CopyUpdateFile key={selected.file.key} updateID={update.id}
        file={selected.file} diffLabel={selected.diffLabel} availability={availability} request={request} />}
      <ModalDialog id={`copy-recreate-${update.id}`} open={restorationOpen}
        title={confirmRestoration?.previous === undefined ? "Recreate deleted copy?" : "Create a new copy?"}
        availability={availability} initialFocus={cancelRestoration} dismissible={!resolving}
        onClose={() => setConfirmRestoration(undefined)}
        footer={<>
          <Button ref={cancelRestoration} variant="secondary" disabled={resolving}
            onClick={() => setConfirmRestoration(undefined)}>Cancel</Button>
          <WorkspaceWriteButton variant="primary" availability={availability} busy={resolving}
            onClick={() => {
              if (confirmRestoration !== undefined) void restoreMissing(confirmRestoration.review.review_version);
            }}>
            {confirmRestoration?.previous === undefined
              ? (restoreLabel ?? "Recreate copy")
              : retryRestoreLabel}
          </WorkspaceWriteButton>
        </>}>
        <div className="file-review-list">
          <p>Destination folder:<br />
            <code className="change-file-text">{update.folder}</code></p>
          <p>Recreate only if you deleted the original. Tracked files include staged edits and deletions; unstaged, untracked, and ignored files won’t come back. Close any editor still using that path and let Git commands finish first.</p>
          <p>If you moved the original folder, return it to that destination instead so two folders don’t share the same Git state.</p>
          {confirmRestoration?.previous === undefined ? null : (
            <PreviousPreparationWarning previous={confirmRestoration.previous} />
          )}
        </div>
      </ModalDialog>
      <ModalDialog id={`copy-resolve-confirm-${update.id}`} open={resolutionConfirmOpen}
        title={`${confirmResolution?.label ?? "Release working copy"}?`}
        availability={availability} initialFocus={cancelResolution} dismissible={!resolving}
        onClose={() => setConfirmResolution(undefined)}
        footer={<>
          <Button ref={cancelResolution} variant="secondary" disabled={resolving}
            onClick={() => setConfirmResolution(undefined)}>Cancel</Button>
          <WorkspaceWriteButton variant="primary" availability={availability} busy={resolving}
            onClick={() => {
              if (confirmResolution !== undefined) {
                void resolve(confirmResolution.resolution, confirmResolution.review.review_version);
              }
            }}>
            {confirmResolution?.label ?? "Release working copy"}
          </WorkspaceWriteButton>
        </>}>
        <div className="file-review-list">
          <p>{confirmResolution === undefined ? null
            : confirmResolution.resolution === "finish"
              ? "Finish update moves the branch to the commit the updated files came from and clears this review."
              : confirmResolution.resolution === "restore"
                ? "Restore previous files reverts the affected files and staged changes to the checked-out commit and clears this review."
                : confirmResolution.reportAgain
                  ? "Your files and commits stay in place. Highbay marks the pending report ‘Could not run’ and reopens the Tester’s work for a new report."
                  : "Your files and commits stay in place. Continuing clears this review without moving or deleting files."}</p>
          {confirmResolution?.previous === undefined ? null : (
            <PreviousPreparationWarning previous={confirmResolution.previous} />
          )}
        </div>
      </ModalDialog>
      <ModalDialog id={`copy-release-deleted-${update.id}`} open={releaseDeletedOpen}
        title="Stop waiting for this missing copy?"
        availability={availability} initialFocus={cancelReleaseDeleted} dismissible={!resolving}
        onClose={() => setConfirmReleaseDeleted(undefined)}
        footer={<>
          <Button ref={cancelReleaseDeleted} variant="secondary" disabled={resolving}
            onClick={() => setConfirmReleaseDeleted(undefined)}>Cancel</Button>
          <WorkspaceWriteButton variant="primary" availability={availability} busy={resolving}
            onClick={() => {
              if (confirmReleaseDeleted !== undefined) {
                void resolve("release_deleted", confirmReleaseDeleted.review.review_version);
              }
            }}>
            Stop waiting
          </WorkspaceWriteButton>
        </>}>
        <div className="file-review-list">
          <p>{update.subject.kind === "branch_update"
            ? <>Commits on <code>{update.subject.branch}</code> stay in Git. Highbay can’t recover uncommitted work, including staged files.</>
            : "Commits on your branches stay in Git. Highbay can’t recover uncommitted work, including staged files."}</p>
          <p>If you moved this folder, save any edits first.</p>
          <p>No files are deleted and no build starts.</p>
          {confirmReleaseDeleted?.previous === undefined ? null : (
            <PreviousPreparationWarning previous={confirmReleaseDeleted.previous} />
          )}
        </div>
      </ModalDialog>
      <CopyRecoveryDialog id={`copy-folder-${update.id}`}
        title={copyRecovery?.target === "destination" ? "Copy destination path" : "Copy stopped attempt path"}
        label={copyRecovery?.label ?? "Folder path"}
        text={copyRecovery?.folder} opener={copyRecovery?.opener} onClose={() => setCopyFolder(undefined)} />
    </DetailPane>
  );
}

// PreviousPreparationWarning names the earlier stopped attempt folder (or its
// absence) as a standalone block without describing the dialog's main action.
function PreviousPreparationWarning({ previous }: {
  previous: WorkingCopyPreparation;
}) {
  if (previous.folder !== undefined) {
    return <>
      <p>Earlier stopped attempt (left untouched):<br />
        <code className="change-file-text">{previous.folder}</code></p>
      <p>Highbay leaves this folder untouched. Copy any files you need out of this earlier attempt folder before continuing (the diffs in this review do not preview its contents).</p>
    </>;
  }
  return (
    <p>Highbay couldn’t locate a folder for the earlier stopped attempt. Copy any files you kept from that earlier attempt somewhere safe before continuing.</p>
  );
}

// roleName names the team role whose working copy the update holds.
function roleName(update: WorkingCopyUpdate): string {
  return update.role.kind === "test_writer" ? "Tester" : "Builder";
}

// reviewOpenerID is the ID of the control in an update's notice that opens
// its review. A stage shows one notice per update.
function reviewOpenerID(updateID: string): string {
  return `copy-update-review-${updateID}`;
}

// CopyUpdateFile opens the exact reviewed Git versions for one listed file.
function CopyUpdateFile({ updateID, file, diffLabel, availability, request }: {
  updateID: string;
  file: WorkingCopyUpdateFile;
  diffLabel: SelectedCopyFile["diffLabel"];
  availability: WorkspaceActionAvailability;
  request: WorkspaceRequest;
}) {
  const [detail, setDetail] = useState<FileChangeDetail>();
  const [error, setError] = useState<string>();
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    void request("get_working_copy_update_file", { update_id: updateID, file: file.key }, controller.signal).then((answer) => {
      if (controller.signal.aborted) return;
      if (answer.ok) setDetail(answer.result);
      else setError(answer.message);
    });
    return () => controller.abort();
  }, [attempt, file.key, request, updateID]);
  return <section className="file-review-list">
    {detail !== undefined ? <FileReviewVersions detail={detail} name={file.name} diffLabel={diffLabel} />
      : error === undefined ? <p role="status">Reading the reviewed file versions…</p>
      : <>
        <p className="workspace-error" role="alert">{error}</p>
        <Button variant="secondary" availability={availability}
          onClick={() => { setError(undefined); setAttempt(attempt + 1); }}>
          Try again
        </Button>
      </>}
  </section>;
}

// copyUpdateEffect explains the checkout condition and the available action.
function copyUpdateEffect(
  review: WorkingCopyUpdateReview,
  update: WorkingCopyUpdate,
  exitRequest: OpenBuildExit | undefined,
): string {
  const branch = update.subject.kind === "branch_update" ? update.subject.branch : undefined;
  const setupSource = review.setup_source;
  const previousPreparation = review.previous_preparation;
  switch (review.status) {
    case "ready_to_finish":
      return "The updated files and staged changes are in place. Finish update moves the branch to the commit they came from.";
    case "ready_to_release":
      if (update.subject.kind === "missing_setup_copy") {
        return "This working copy is clean on its branch. Release working copy clears this review so you can retry build setup.";
      }
      return "The affected files and staged changes agree with the branch. Release working copy lets Highbay use it again.";
    case "ready_to_release_report_again":
      return "Your files and commits stay in place. Highbay marks the pending report ‘Could not run’ and reopens the Tester’s work for a new report.";
    case "ready_to_release_deleted":
      if (branch !== undefined) {
        return `This path is empty and Git has no working copy registered for it or its branch. Stop waiting so a future build can prepare a fresh copy. Commits on ${branch} stay in Git.`;
      }
      return "This path is empty and Git has no working copy registered for it. Stop waiting so you can retry build setup with a fresh copy. Commits on your branches stay in Git.";
    case "ready_to_release_moved":
      return "No working copy is registered at this path. Another working copy exists elsewhere, and Highbay can’t confirm whether it is the original. Release working copy clears this review without moving or deleting files so you can retry build setup.";
    case "ready_to_recreate":
      if (previousPreparation !== undefined) {
        return "The folder is missing, and an earlier attempt stopped and may have left files behind. Copy any files you need out of that folder before trying again. Creating a new copy leaves that earlier folder untouched and restores tracked files with staged edits and deletions only.";
      }
      if (setupSource?.staged_edits) {
        const after = update.subject.kind === "missing_setup_copy"
          ? "Build setup stays stopped for review."
          : "This review stays open afterward.";
        return `The folder is missing. If you moved it, put it back and choose Check again. If you deleted it, review the staged changes below. Highbay can restore tracked files with staged edits and deletions only; unstaged, untracked, and ignored files won’t come back. ${after}`;
      }
      if (setupSource?.branch !== undefined) {
        return "The folder is missing. If you moved it, put it back and choose Check again. If you deleted it, recreating restores a clean copy of this branch; unstaged, untracked, and ignored files won’t come back.";
      }
      return "The folder is missing. If you moved it, put it back and choose Check again. If you deleted it, recreating restores this commit without a branch; unstaged, untracked, and ignored files won’t come back. Save or branch your work before releasing it.";
    case "mixed":
      return "Some affected files or staged changes differ from the recorded update. Compare the committed versions below with your copy. Save any work you want to keep outside this working copy, then restore only the affected files and staged changes to match the checked-out branch.";
    case "ready_to_restore":
      return "These files were installed for an earlier assignment. Stop editing this copy and let Git commands finish. Restore previous files puts the affected files and staged changes back to the checked-out commit and releases the copy.";
    case "restore_blocked":
      return "An ignored path would be overwritten by restoring the previous files. Move the ignored work that overlaps the listed paths somewhere safe, then check again.";
    case "paused":
      return "The updated files are in place. Resume the build or finish its setup to make Finish update available.";
    case "copy_replaced":
      return "Another file, folder, or working copy is now at this path. Copy any files you want to keep somewhere safe, move it aside—using Git if it is a linked working copy you own—then check again.";
    case "registration_gone":
      return `This folder and its Git staging state are gone while an open build needs it. ${openBuildExitStep(exitRequest)}`;
    case "registration_changed":
      return "Git links this path to a different working copy, or links the original copy to another folder. If you moved the original folder with its Git setup, return it here; if you own another linked copy here, move it aside with Git without removing its setup, then check again.";
    case "branch_in_use":
      return review.branch_in_use_reason === undefined
        ? "Another working copy outside this slot holds this build branch. Free that branch, then check again."
        : review.branch_in_use_reason.replace(/^[a-z]/, (lead) => lead.toUpperCase());
    case "registration_locked":
      return "Git has locked this working copy’s setup. Check with the person who locked it before trying again.";
    case "staged_state_unusable":
      return "Highbay can’t verify that the staged files still match a clean Git index. Return the original folder if you have it, then check again.";
    case "recreation_unsupported":
      return "Highbay can’t safely place a recreated copy on this filesystem. Return the original folder if you have it.";
    case "needs_reconciliation":
      return reconciliationEffect(review.reconciliation, exitRequest, setupSource, update.subject.kind);
    case "inspection_incomplete":
      return "Git could not finish inspecting this working copy. Resolve any Git error or filesystem issue in the folder, then check again.";
    case "waiting_for_tester_check":
      return "An acceptance-test check is currently using this working copy. Wait for that check to finish, then check again.";
    case "busy":
      return "Git or Highbay is using this copy. Check again after that operation ends.";
    case "git_index_locked":
      return "This working copy’s Git index is locked. Wait for Git, Highbay or another tool to finish, then check again. If the lock remains, find which program created it. Remove the lock only after confirming that operation has ended.";
    case "evidence_missing":
      return "Save any files and staged changes you want to keep outside this working copy. The entire copy must agree with its recorded branch before Highbay can use it again.";
  }
}

// openBuildExitStep builds one consistent next step for reviews held by an open build.
function openBuildExitStep(exitRequest: OpenBuildExit | undefined, alternative?: string): string {
  if (exitRequest === undefined) {
    return alternative === undefined
      ? "End the open build first, then choose Check again or reopen Review working copy."
      : `${alternative}, or end the open build first, then choose Check again.`;
  }
  const dependents = exitRequest.hasDependentChanges ? " Dependent requests return for review." : "";
  return alternative === undefined
    ? `Set “${exitRequest.title}” aside to end the build.${dependents} When the build ends, reopen Review working copy.`
    : `${alternative}, or set “${exitRequest.title}” aside to end the build.${dependents} When the build ends, reopen Review working copy.`;
}

// reconciliationEffect explains why a present copy needs review before release.
function reconciliationEffect(
  reconciliation: WorkingCopyReconciliation | undefined,
  exitRequest: OpenBuildExit | undefined,
  setupSource: WorkingCopyUpdateReview["setup_source"],
  subjectKind: WorkingCopyUpdate["subject"]["kind"],
): string {
  const stopReason = subjectKind === "missing_setup_copy"
    ? "build setup stays stopped"
    : "this review stays open";
  switch (reconciliation?.reason) {
    case "changed_files":
      if (setupSource?.staged_edits) {
        return `The folder has uncommitted changes, so ${stopReason}. Review the staged changes below and check the folder for other edits (staged and on-disk versions can differ, including staged deletions). Back up both outside this folder before restoring a clean checkout on the build branch. Then choose Check again.`;
      }
      if (setupSource !== undefined) {
        return `The folder has unstaged or untracked changes (Git has no staged changes), so ${stopReason}. Check the folder, back up anything you want to keep outside it before restoring a clean checkout on the build branch, then choose Check again.`;
      }
      return `The folder has uncommitted changes, and Highbay couldn’t read staged changes safely from Git, so ${stopReason}. Resolve the Git error or access issue and inspect staged, unstaged, and untracked edits before changing or cleaning this folder. Then choose Check again.`;
    case "ignored_files":
      return "This working copy contains ignored files that a later build could expose or disturb. Move them out of this folder, then check again.";
    case "unchecked_files":
      return "Git is configured to skip checking some tracked files in this working copy. Clear assume-unchanged or skip-worktree entries after saving any edits, then check again.";
    case "unkept_commit":
      return "This working copy is on a detached commit. Save the commit on a branch or switch to a local branch before releasing it, then check again.";
    case "other_branch": {
      const name = reconciliation.branch ?? "another branch";
      return `This copy is clean on ${name}, while the open build needs its build branch. ${openBuildExitStep(exitRequest, "Switch it to the build branch")}`;
    }
    case "later_commits": {
      const name = reconciliation.branch ?? "its recorded branch";
      return `This copy has newer commits on ${name} beyond the interrupted update while the open build is active. Your commits stay in Git. ${openBuildExitStep(exitRequest)}`;
    }
    case "unrelated_commits": {
      const name = reconciliation.branch ?? "its recorded branch";
      return `This copy is on a commit on ${name} outside the interrupted update’s history while the open build is active. Your commits stay in Git. ${openBuildExitStep(exitRequest)}`;
    }
    case "different_report":
      return `The open build has a newer acceptance-test report waiting that does not match this earlier review. ${openBuildExitStep(exitRequest)}`;
    case "additional_entries":
      return "This folder contains extra files or folders beyond what Git restored. Save anything you want to keep elsewhere and clean the folder, then check again.";
    default:
      return "This working copy has changes that must be reviewed before Highbay can use it again. Save any work you want to keep, then check again.";
  }
}
