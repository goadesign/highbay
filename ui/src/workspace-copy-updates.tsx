// Project and Build expose the same saved checkout updates, even when an
// earlier Build has already closed.
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import type {
  FileChangeDetail, ResolveWorkingCopyUpdateRequest, WorkingCopyPreparation, WorkingCopyUpdate,
  WorkingCopyUpdateFile, WorkingCopyUpdateReview, WorkspaceOverview,
} from "./types";
import {
  Button, DetailPane, FileReviewPager, FileReviewRows, FileReviewVersions, ModalDialog, useFocusOnRemoval,
} from "./ui";
import type { WorkspaceRequest } from "./workspace-route";

interface CopyUpdateActions {
  disabled: boolean;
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
  ready_to_recreate: { resolution: "recreate", label: "Recreate from staged changes" },
};

const retryCopyLabel = "Try again with a new copy";

export function WorkspaceCopyUpdates({ workspace, updates = workspace.working_copy_updates, withinDetail, ...actions }: CopyUpdateActions & {
  workspace: WorkspaceOverview;
  updates?: WorkingCopyUpdate[];
  withinDetail?: boolean;
}) {
  const target = workspace.open_build?.target_progress;
  const buildState = `${workspace.open_build?.started_at ?? ""} ${target?.target.id ?? ""} ${target?.paused ?? false} ${target?.setup.progress.state ?? ""}`;
  return updates.map((update) => (
    <CopyUpdateNotice key={update.id} update={update} buildState={buildState} withinDetail={withinDetail} {...actions} />
  ));
}

function CopyUpdateNotice({ update, buildState, withinDetail, disabled, request, onRefresh }: CopyUpdateActions & {
  update: WorkingCopyUpdate;
  buildState: string;
  withinDetail?: boolean;
}) {
  const [opened, setOpened] = useState(false);
  const [wasInterrupted, setInterrupted] = useState(!update.busy);
  const workspaceView = useRef<HTMLElement>(null);
  const opener = useRef<HTMLButtonElement>(null);
  const recoverFocus = useFocusOnRemoval(workspaceView);
  const noticeRef = useCallback((node: HTMLElement | null) => {
    workspaceView.current = node?.ownerDocument.getElementById("highbay-workspace-view") ?? null;
    return recoverFocus(node);
  }, [recoverFocus]);
  const headingID = `copy-update-title-${update.id}`;
  const Heading = withinDetail ? "h3" : "h2";
  const roleName = update.role === "test_writer" ? "Tester" : "Builder";
  useEffect(() => {
    if (!update.busy) setInterrupted(true);
  }, [update.busy]);
  if (update.busy && !wasInterrupted) return null;
  return (
    <section ref={noticeRef} className="adoption-card" data-placement={withinDetail ? "below" : undefined}
      aria-labelledby={headingID}>
      <div className="adoption-title">
        <Heading id={headingID}>Working copy update interrupted</Heading>
        {withinDetail ? null : <p>{roleName} · <code>{update.folder}</code></p>}
      </div>
      <div className="adoption-actions">
        <Button ref={opener} variant="secondary" disabled={disabled} onClick={() => setOpened(true)}>
          Review working copy
        </Button>
      </div>
      {opened ? <CopyUpdateReview update={update} buildState={buildState} roleName={roleName}
        disabled={disabled} request={request} returnFocusTo={opener} onClose={() => setOpened(false)}
        onResolved={() => { setOpened(false); onRefresh(); }} /> : null}
    </section>
  );
}

function CopyUpdateReview({ update, buildState, roleName, disabled, request, returnFocusTo, onClose, onResolved }:
  Omit<CopyUpdateActions, "onRefresh"> & {
    update: WorkingCopyUpdate;
    buildState: string;
    roleName: string;
    returnFocusTo: React.RefObject<HTMLButtonElement | null>;
    onClose: () => void;
    onResolved: () => void;
  }) {
  const [offsets, setOffsets] = useState([0]);
  const [reload, setReload] = useState(0);
  const [loaded, setLoaded] = useState<{ offset: number; read: number; buildState: string; result: WorkingCopyUpdateReview }>();
  const [error, setError] = useState<string>();
  const [resolving, setResolving] = useState(false);
  const [confirmRecreation, setConfirmRecreation] = useState<{ previous: WorkingCopyPreparation | undefined }>();
  const cancelRecreation = useRef<HTMLButtonElement>(null);
  const [selected, setSelected] = useState<WorkingCopyUpdateFile>();
  const heading = useRef<HTMLHeadingElement>(null);
  const paneBody = useRef<HTMLDivElement>(null);
  const fileBack = useRef<HTMLButtonElement>(null);
  const fileReturn = useRef<{ opener: HTMLButtonElement; top: number }>(undefined);
  const offset = offsets.at(-1) ?? 0;
  const loading = loaded?.offset !== offset || loaded.read !== reload || loaded.buildState !== buildState;
  const review = loaded?.buildState === buildState ? loaded.result : undefined;
  const action = review === undefined ? undefined : copyUpdateActions[review.status];
  const previousPreparation = review?.previous_preparation;
  const previousFolder = previousPreparation?.folder;
  const recreationOpen = confirmRecreation !== undefined && action?.resolution === "recreate" &&
    confirmRecreation.previous?.id === previousPreparation?.id;
  const effectID = `copy-update-effect-${update.id}`;
  const busy = (loading && error === undefined) || resolving;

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
    const file = review?.files.find((entry) => entry.key === key);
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
    setConfirmRecreation(undefined);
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
      sub={selected === undefined ? <>{roleName} · <code>{update.branch}</code></> : undefined}
      readingHeader={selected === undefined ? undefined : {}}
      headingRef={heading} bodyRef={paneBody} back={selected === undefined ? undefined : {
        onClick: () => setSelected(undefined), ref: fileBack, text: "Back to affected files",
      }}
      returnFocusTo={returnFocusTo} onClose={onClose}>
      <div className="file-review-list" hidden={selected !== undefined}>
        <section className="file-review-list" aria-labelledby={`copy-update-condition-${update.id}`}>
          <h3 id={`copy-update-condition-${update.id}`}>Working copy</h3>
          <p><code>{update.folder}</code></p>
          {review === undefined
            ? error === undefined ? <p role="status">Checking the working copy…</p> : null
            : <p id={effectID}>
              {previousPreparation === undefined ? copyUpdateEffect(review.status)
                : previousFolder === undefined
                  ? "Highbay could not find the folder from the last attempt. If you deleted the original, try again to make a new copy from Git’s staged files."
                  : <>Files from the last attempt stay at <code className="change-file-text">{previousFolder}</code>. If you deleted the original, try again to make a new copy from Git’s staged files.</>}
            </p>}
          {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
          <div className="adoption-actions">
            {action === undefined || (error !== undefined && (loading || previousPreparation === undefined)) ? (
              <Button variant="secondary" disabled={disabled} busy={busy} onClick={checkAgain}>Check again</Button>
            ) : (
              <Button variant="primary" disabled={disabled} busy={busy}
                aria-describedby={effectID} onClick={() => {
                  if (action.resolution === "recreate") setConfirmRecreation({ previous: previousPreparation });
                  else void resolve(action.resolution);
                }}>
                {previousPreparation === undefined ? action.label : retryCopyLabel}
              </Button>
            )}
          </div>
        </section>
        {review === undefined ? null : (
          <section className="file-review-list" aria-labelledby={`copy-update-files-${update.id}`}>
            <h3 id={`copy-update-files-${update.id}`}>Files affected by this update</h3>
            {!review.comparison_available ? <p>A recorded Git commit is unavailable. The file comparison can’t be opened.</p>
              : review.total_paths === 0 ? <p>The recorded commits have the same files.</p>
              : <>
                <FileReviewPager offset={loaded?.offset ?? 0} shown={review.files.length} total={review.total_paths}
                  navigation={review.total_paths <= review.files.length ? undefined : {
                    busy,
                    onPrevious: offsets.length > 1 ? () => changePage(offsets.slice(0, -1)) : undefined,
                    onNext: review.next_offset === undefined ? undefined : () => {
                      const next = review.next_offset;
                      if (next !== undefined) changePage([...offsets, next]);
                    },
                  }} />
                <FileReviewRows label="Affected tracked files" files={review.files} disabled={busy || disabled}
                  onOpen={openFile} />
              </>}
          </section>
        )}
      </div>
      {selected === undefined ? null : <CopyUpdateFile key={selected.key} updateID={update.id} file={selected}
        disabled={disabled} request={request} />}
      <ModalDialog id={`copy-recreate-${update.id}`} open={recreationOpen}
        title={confirmRecreation?.previous === undefined ? "Recreate the deleted working copy?" : "Make a new copy from staged files?"}
        initialFocus={cancelRecreation} dismissible={!resolving}
        onClose={() => setConfirmRecreation(undefined)}
        footer={<>
          <Button ref={cancelRecreation} variant="secondary" disabled={resolving}
            onClick={() => setConfirmRecreation(undefined)}>Cancel</Button>
          <Button variant="primary" disabled={disabled} busy={resolving}
            onClick={() => void resolve("recreate", confirmRecreation?.previous)}>
            {confirmRecreation?.previous === undefined ? "Recreate deleted copy" : retryCopyLabel}
          </Button>
        </>}>
        <p>Recreate only if you deleted the original. Stop editing the copy and let Git commands finish.</p>
        <p>Highbay can recreate the files Git had staged. Unstaged edits, untracked files and ignored files can only come from the original folder.</p>
        <p>If you moved the original, return it to this folder. A recreated folder would share its Git staging area with the moved copy.</p>
        {confirmRecreation?.previous?.folder === undefined ? null :
          <p>Files from the last attempt stay in the folder shown in the review.</p>}
      </ModalDialog>
    </DetailPane>
  );
}

// CopyUpdateFile opens just the recorded committed versions for this file.
function CopyUpdateFile({ updateID, file, disabled, request }: {
  updateID: string;
  file: WorkingCopyUpdateFile;
  disabled: boolean;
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
        <Button variant="secondary" disabled={disabled} onClick={() => { setError(undefined); setAttempt(attempt + 1); }}>
          Try again
        </Button>
      </>}
  </section>;
}

// copyUpdateEffect explains the checkout condition and the available action.
function copyUpdateEffect(status: WorkingCopyUpdateReview["status"]): string {
  switch (status) {
    case "ready_to_finish":
      return "The updated files and staged changes are in place. Finish update moves the branch to the commit they came from.";
    case "ready_to_release":
      return "The affected files and staged changes agree with the branch. Release working copy lets Highbay use it again.";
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
    case "copy_missing":
      return "Return the original working copy to this folder to continue.";
    case "copy_replaced":
      return "This path now holds a different file or folder. Move it somewhere safe before returning the original or checking again.";
    case "registration_gone":
      return "Git no longer has the original copy’s staging area. Recover the original working copy and its Git registration from a backup, then check again.";
    case "registration_changed":
      return "Git records a different working copy here or records the original elsewhere. Return the original with its Git registration, then check again.";
    case "registration_locked":
      return "Git has locked the original working copy’s registration. Check with the person who locked it before trying again.";
    case "branch_changed":
      return "The registered branch or commit has changed since the interrupted update. Return the original copy to review its current files.";
    case "staged_state_unusable":
      return "Highbay could not verify the original copy’s staging area. Return the original folder if you have it, then check again.";
    case "recreation_unsupported":
      return "Highbay cannot safely publish the recreated copy on this filesystem. Return the original folder if you have it.";
    case "busy":
      return "Git or Highbay is using this copy. Check again after that operation ends.";
    case "git_index_locked":
      return "The copy has a Git index lock. If a Git operation is running, let it finish. If the lock remains, ask the person who manages this checkout to check it.";
    case "evidence_missing":
      return "Save any files and staged changes you want to keep outside this working copy. The entire copy must agree with its recorded branch before Highbay can use it again.";
  }
}
