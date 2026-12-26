// Project and Build expose the same saved checkout updates, even when an
// earlier Build has already closed. The page shows one review of an update
// at a time, opened from that update's notice, and keeps it open while the
// stage behind it changes.
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type {
  BrowserSession, FileChangeDetail, ResolveWorkingCopyUpdateRequest, WorkingCopyPreparation, WorkingCopyUpdate,
  WorkingCopyUpdateFile, WorkingCopyUpdateReview, WorkspaceOverview,
} from "./types";
import {
  Button, DetailPane, FileReviewPager, FileReviewRows, FileReviewVersions, ModalDialog, useFocusOnRemoval,
} from "./ui";
import type { SetAsideSelection } from "./features/build/set-aside-dialog";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "./workspace-route";

// OpenBuildExit pairs the direct Set aside action for the open build's first
// request with its current workspace action availability.
export interface OpenBuildExit {
  title: string;
  hasDependentChanges: boolean;
  availability: WorkspaceActionAvailability;
  open: () => void;
}

// openBuildExit is the direct Set aside for the open build's first included
// request, which a working copy review offers while the build waits on it.
// A request without its Set aside (its title is unread) or a build whose
// verification can't be read offers none.
export function openBuildExit(
  workspace: WorkspaceOverview, first: SetAsideSelection | undefined,
  availability: WorkspaceActionAvailability, select: (selection: SetAsideSelection) => void,
): OpenBuildExit | undefined {
  if (workspace.open_build?.target_progress?.phase === "verification_unreadable" || first?.kind !== "included") return undefined;
  return { title: first.title, hasDependentChanges: first.hasDependentChanges, availability, open: () => select(first) };
}

interface CopyUpdateActions {
  // availability is the workspace's action availability. While the workspace
  // reconnects, every review action keeps its place and focus and waits.
  availability: WorkspaceActionAvailability;
  request: WorkspaceRequest;
  onRefresh: () => void;
}

const copyUpdateActions: Partial<Record<WorkingCopyUpdateReview["status"], {
  resolution: ResolveWorkingCopyUpdateRequest["resolution"];
  label: string;
}>> = {
  ready_to_finish: { resolution: "finish", label: "Finish update" },
  ready_to_restore: { resolution: "restore", label: "Restore previous files" },
  ready_to_release: { resolution: "release", label: "Release working copy" },
  ready_to_release_deleted: { resolution: "release_deleted", label: "Stop waiting for missing copy" },
  ready_to_recreate: { resolution: "recreate", label: "Recreate from staged changes" },
};

const retryCopyLabel = "Try again with a new copy";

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
  return (
    <>
      {children(openReview)}
      {shown === undefined || update === undefined ? null : (
        <CopyUpdateReview key={update.id} update={update} buildState={buildState} endOpenBuild={endOpenBuild}
          returnFocusTo={shown.opener} onClose={() => setShown(undefined)}
          onResolved={() => { setShown(undefined); onRefresh(); }} {...reviewActions} />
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
  useEffect(() => {
    if (!update.busy) setInterrupted(true);
  }, [update.busy]);
  if (update.busy && !wasInterrupted) return null;
  return (
    <section ref={noticeRef} className="adoption-card" data-placement={withinDetail ? "below" : undefined}
      aria-labelledby={headingID}>
      <div className="adoption-title">
        <Heading id={headingID}>Working copy update interrupted</Heading>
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
  const [offsets, setOffsets] = useState([0]);
  const [reload, setReload] = useState(0);
  const [loaded, setLoaded] = useState<{ offset: number; read: number; buildState: string; result: WorkingCopyUpdateReview }>();
  const [error, setError] = useState<string>();
  const [resolving, setResolving] = useState(false);
  // confirmation is the deleted-copy choice being confirmed, for the review
  // read that offered it.
  const [confirmation, setConfirmation] = useState<{
    resolution: "recreate" | "release_deleted";
    previous?: WorkingCopyPreparation;
    review: WorkingCopyUpdateReview;
  }>();
  const cancelRecreation = useRef<HTMLButtonElement>(null);
  const cancelReleaseDeleted = useRef<HTMLButtonElement>(null);
  const [selected, setSelected] = useState<WorkingCopyUpdateFile>();
  const heading = useRef<HTMLHeadingElement>(null);
  const paneBody = useRef<HTMLDivElement>(null);
  const fileBack = useRef<HTMLButtonElement>(null);
  const fileReturn = useRef<{ opener: HTMLButtonElement; top: number }>(undefined);
  const offset = offsets.at(-1) ?? 0;
  const pageLoading = loaded?.offset !== offset || loaded.read !== reload;
  const loading = pageLoading || loaded.buildState !== buildState;
  // The status and its action hold only for the build state they were read
  // in. The affected files come from the update's recorded commits, which a
  // build change leaves alone, so the list, its page and the reader's place
  // stay while the review reads its status again.
  const review = loaded?.buildState === buildState ? loaded.result : undefined;
  const listed = loaded?.result;
  const action = review === undefined ? undefined : copyUpdateActions[review.status];
  const previousPreparation = review?.previous_preparation;
  const previousFolder = previousPreparation?.folder;
  const canRetryRecreation = action?.resolution === "recreate" && previousPreparation !== undefined;
  const exitForReview = review?.status === "registration_gone" ? endOpenBuild : undefined;
  // A confirmation ends with the read that offered it: Check again or a
  // build change closes it for good, unless its choice is already on its way.
  if (confirmation !== undefined && !resolving && confirmation.review !== review) setConfirmation(undefined);
  const recreationOpen = confirmation?.resolution === "recreate";
  const releaseDeletedOpen = confirmation?.resolution === "release_deleted";
  const effectID = `copy-update-effect-${update.id}`;
  const busy = (loading && error === undefined) || resolving;
  // File links follow FileReviewRows' shared contract: like every file list,
  // they open only on a current session. They wait for their own page only,
  // since a build change does not change the files.
  const filesClosed = (pageLoading && error === undefined) || resolving || availability !== "available";
  // The notice that opened the review may have left with its build. Closing
  // then returns focus to the notice now shown for the same update, or to
  // the workspace. DetailPane reads this when the review closes.
  const currentOpener = useMemo(() => ({
    get current(): HTMLElement | null {
      return document.getElementById(reviewOpenerID(update.id)) ?? document.getElementById("highbay-workspace-view");
    },
  }), [update.id]);

  useEffect(() => {
    const controller = new AbortController();
    void request("get_working_copy_update", { update_id: update.id, offset }, controller.signal).then((answer) => {
      if (controller.signal.aborted) return;
      if (answer.ok) setLoaded({ offset, read: reload, buildState, result: answer.result });
      else setError(answer.message);
    });
    return () => controller.abort();
  }, [buildState, offset, reload, request, update.id]);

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

  function openFile(key: string, opener: HTMLButtonElement) {
    const file = listed?.files.find((entry) => entry.key === key);
    if (file === undefined) return;
    fileReturn.current = { opener, top: paneBody.current?.scrollTop ?? 0 };
    setSelected(file);
  }

  function changePage(pageOffsets: number[]) {
    setError(undefined);
    setOffsets(pageOffsets);
  }

  function checkAgain() {
    setError(undefined);
    setReload((n) => n + 1);
  }

  async function resolve(resolution: ResolveWorkingCopyUpdateRequest["resolution"], previous?: WorkingCopyPreparation) {
    setResolving(true);
    setError(undefined);
    const answer = previous === undefined
      ? await request("resolve_working_copy_update", { update_id: update.id, resolution })
      : await request("retry_working_copy_recreation", { update_id: update.id, preparation_id: previous.id });
    setResolving(false);
    setConfirmation(undefined);
    if (answer.ok && resolution !== "recreate") {
      onResolved();
    } else {
      if (!answer.ok) setError(answer.message);
      setReload((n) => n + 1);
    }
  }

  return (
    <DetailPane place="side" title={selected?.name ?? "Review working copy"}
      returnTo={selected === undefined ? "the working copy update" : "the working copy review"}
      sub={selected === undefined ? <>{roleName(update)} · <code>{update.branch}</code></> : undefined}
      readingHeader={selected === undefined ? undefined : {}}
      headingRef={heading} bodyRef={paneBody} back={selected === undefined ? undefined : {
        onClick: () => setSelected(undefined), ref: fileBack, text: "Back to affected files",
      }}
      returnFocusTo={returnFocusTo} fallbackFocusTo={currentOpener} onClose={onClose}>
      <div className="file-review-list" hidden={selected !== undefined}>
        <section className="file-review-list" aria-labelledby={`copy-update-condition-${update.id}`}>
          <h3 id={`copy-update-condition-${update.id}`}>Working copy</h3>
          <p><code>{update.folder}</code></p>
          {review === undefined
            ? error === undefined ? <p role="status">Checking the working copy…</p> : null
            : <>
              <p id={effectID}>{copyUpdateEffect(review.status, exitForReview, update.branch)}</p>
              {previousPreparation === undefined ? null : previousFolder === undefined
                ? <p>Highbay couldn’t find the folder from the last unverified attempt.</p>
                : <p>Files from the last unverified attempt stay at:<br />
                  <code className="change-file-text">{previousFolder}</code></p>}
            </>}
          {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
          <div className="adoption-actions">
            {exitForReview !== undefined ? (
              <>
                <Button variant="primary" availability={exitForReview.availability}
                  aria-describedby={effectID} onClick={exitForReview.open}>
                  Set aside…
                </Button>
                <Button variant="secondary" availability={availability} busy={busy} onClick={checkAgain}>Check again</Button>
              </>
            ) : action === undefined || (error !== undefined && (loading || !canRetryRecreation)) ? (
              <Button variant="secondary" availability={availability} busy={busy} onClick={checkAgain}>Check again</Button>
            ) : (
              <Button variant="primary" availability={availability} busy={busy}
                aria-describedby={effectID} onClick={() => {
                  if (review === undefined) return;
                  if (action.resolution === "recreate" || action.resolution === "release_deleted") {
                    setConfirmation({ resolution: action.resolution, previous: previousPreparation, review });
                  } else {
                    void resolve(action.resolution);
                  }
                }}>
                {canRetryRecreation ? retryCopyLabel : action.label}
              </Button>
            )}
          </div>
        </section>
        {listed === undefined ? null : (
          <section className="file-review-list" aria-labelledby={`copy-update-files-${update.id}`}>
            <h3 id={`copy-update-files-${update.id}`}>Files affected by this update</h3>
            {!listed.comparison_available ? <p>A recorded Git commit is unavailable. The file comparison can’t be opened.</p>
              : listed.total_paths === 0 ? <p>The recorded commits have the same files.</p>
              : <>
                <FileReviewPager offset={loaded?.offset ?? 0} shown={listed.files.length} total={listed.total_paths}
                  navigation={listed.total_paths <= listed.files.length ? undefined : {
                    busy,
                    onPrevious: offsets.length > 1 ? () => changePage(offsets.slice(0, -1)) : undefined,
                    onNext: listed.next_offset === undefined ? undefined : () => {
                      const next = listed.next_offset;
                      if (next !== undefined) changePage([...offsets, next]);
                    },
                  }} />
                <FileReviewRows label="Affected tracked files" files={listed.files} disabled={filesClosed}
                  onOpen={openFile} />
              </>}
          </section>
        )}
      </div>
      {selected === undefined ? null : <CopyUpdateFile key={selected.key} updateID={update.id} file={selected}
        availability={availability} request={request} />}
      <ModalDialog id={`copy-recreate-${update.id}`} open={recreationOpen}
        title={confirmation?.previous === undefined ? "Recreate the deleted working copy?" : "Make a new copy from staged files?"}
        initialFocus={cancelRecreation} dismissible={!resolving}
        onClose={() => setConfirmation(undefined)}
        footer={<>
          <Button ref={cancelRecreation} variant="secondary" disabled={resolving}
            onClick={() => setConfirmation(undefined)}>Cancel</Button>
          <Button variant="primary" availability={availability} busy={resolving}
            onClick={() => void resolve("recreate", confirmation?.previous)}>
            {confirmation?.previous === undefined ? "Recreate deleted copy" : retryCopyLabel}
          </Button>
        </>}>
        <p>Recreate only if you deleted the original. Stop editing the copy and let Git commands finish.</p>
        <p>Highbay can recreate the files Git had staged. Unstaged edits, untracked files and ignored files can only come from the original folder.</p>
        <p>If you moved the original, return it to this folder. A recreated folder would share its Git staging area with the moved copy.</p>
        {confirmation?.previous?.folder === undefined ? null :
          <p>Files from the last attempt stay in the folder shown in the review.</p>}
      </ModalDialog>
      <ModalDialog id={`copy-release-deleted-${update.id}`} open={releaseDeletedOpen}
        title="Stop waiting for this missing copy?"
        initialFocus={cancelReleaseDeleted} dismissible={!resolving}
        onClose={() => setConfirmation(undefined)}
        footer={<>
          <Button ref={cancelReleaseDeleted} variant="secondary" disabled={resolving}
            onClick={() => setConfirmation(undefined)}>Cancel</Button>
          <Button variant="primary" availability={availability} busy={resolving}
            onClick={() => void resolve("release_deleted")}>
            Stop waiting
          </Button>
        </>}>
        <div className="file-review-list">
          <p>Commits on <code>{update.branch}</code> stay in Git. Highbay can’t recover uncommitted work, including staged files.</p>
          <p>If you moved this folder, save any edits first.</p>
          <p>No files are deleted and no build starts.</p>
          {confirmation?.review.previous_preparation?.folder === undefined ? null :
            <p>Unverified files from the last attempt stay in the folder shown in the review.</p>}
        </div>
      </ModalDialog>
    </DetailPane>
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

// CopyUpdateFile opens just the recorded committed versions for this file.
function CopyUpdateFile({ updateID, file, availability, request }: {
  updateID: string;
  file: WorkingCopyUpdateFile;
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
    {detail !== undefined ? <FileReviewVersions detail={detail} name={file.name} diffLabel="Recorded update" />
      : error === undefined ? <p role="status">Reading the committed file versions…</p>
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
  status: WorkingCopyUpdateReview["status"],
  exitRequest: OpenBuildExit | undefined,
  branch: string,
): string {
  switch (status) {
    case "ready_to_finish":
      return "The updated files and staged changes are in place. Finish update moves the branch to the commit they came from.";
    case "ready_to_release":
      return "The affected files and staged changes agree with the branch. Release working copy lets Highbay use it again.";
    case "ready_to_release_deleted":
      return `Both this folder and Git’s saved staging state for it are gone, so Highbay can’t recreate staged files. Commits on ${branch} stay in Git. Stop waiting for this missing copy so a future build setup can make a fresh working copy.`;
    case "ready_to_recreate":
      return "Return the original working copy here if you moved it. If you deleted it, stop editing the copy and recreate the files Git had staged. You can review the recreated copy before releasing it.";
    case "mixed":
      return "Some affected files or staged changes differ from the recorded update. Compare the committed versions below with your copy. Save any work you want to keep outside this working copy, then restore only the affected files and staged changes to match the checked-out branch.";
    case "ready_to_restore":
      return "These files were installed for an earlier assignment. Stop editing this copy and let Git commands finish. Restore previous files puts the affected files and staged changes back to the checked-out commit and releases the copy.";
    case "restore_blocked":
      return "An ignored path would be overwritten by restoring the previous files. Move the ignored work that overlaps the listed paths somewhere safe, then check again.";
    case "paused":
      return "The updated files are in place. Resume the build or finish its setup to make Finish update available.";
    case "copy_replaced":
      return "A file or folder is now at this path without a matching Git working copy. Check its contents and save any files you want to keep elsewhere, then move it aside and check again.";
    case "registration_gone": {
      if (exitRequest === undefined) {
        return "This folder and its Git staging state are gone while an open build is using it. End the open build first. When the build ends, reopen Review working copy.";
      }
      const dependents = exitRequest.hasDependentChanges ? " Dependent requests return for review." : "";
      return `This folder and its Git staging state are gone while an open build is using it. Set “${exitRequest.title}” aside to end the build.${dependents} When the build ends, reopen Review working copy.`;
    }
    case "registration_changed":
      return "Git links this path to a different working copy, or links the original copy to another folder. If you moved the original folder with its Git setup, return it here, then check again.";
    case "registration_locked":
      return "Git has locked this working copy’s setup. Check with the person who locked it before trying again.";
    case "staged_state_unusable":
      return "Highbay can’t verify that the staged files still match the interrupted update or its branch. Return the original folder if you have it, then check again.";
    case "recreation_unsupported":
      return "Highbay can’t safely place a recreated copy on this filesystem. Return the original folder if you have it.";
    case "busy":
      return "Git or Highbay is using this copy. Check again after that operation ends.";
    case "git_index_locked":
      return "A Git index lock is blocking this working copy. Let any running Git command finish, then check again. If no Git command is running, inspect the checkout’s lock before trying again.";
    case "evidence_missing":
      return "Save any files and staged changes you want to keep outside this working copy. The entire copy must agree with its recorded branch before Highbay can use it again.";
  }
}
