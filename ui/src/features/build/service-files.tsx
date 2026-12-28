// Build lets the owner read one service's working files or checked commits.
// A live read and a checked comparison keep separate selections.
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { displayFilePath } from "../../domain/file-paths";
import type { Failure, Outcome } from "../../transport";
import type {
  CommittedChanges, FileChangeDetail, ServiceCommitFiles, WorkingCopyFile, WorkingCopyFileDetail, WorkingCopyFiles,
} from "../../types";
import {
  Button, DetailPane, FileComparison, FileReviewPager, FileReviewRows, FileReviewTabs,
  FileReviewVersions, FileVersion, LinkButton, TextInput, type ActionAvailability, type FileReviewTab,
} from "../../ui";
import type { ServiceFilesSelection } from "../../workspace-adoption-controller";
import type { WorkspaceRequest } from "../../workspace-route";
import type { ServiceFilesSource } from "./build-model";

interface ServiceFilesPaneProps {
  selection: ServiceFilesSelection;
  // builder names the service's Builder ("Orders Builder"). The title calls
  // its files earlier while available is false.
  builder: string;
  available: boolean;
  // availability reflects workspace connection state, separate from whether
  // the opened source itself is still current (available).
  availability: ActionAvailability;
  nextSource?: ServiceFilesSource;
  // serviceLeft says the current build no longer has this service, which
  // Build states only after reading the current target's services.
  serviceLeft: boolean;
  returnFocusTo?: HTMLElement;
  onOpenSource?: (source: ServiceFilesSource) => void;
  request: WorkspaceRequest;
  onClose: () => void;
}

type FileListing =
  | { type: "working_copy"; value: WorkingCopyFiles }
  | { type: "checked"; value: ServiceCommitFiles };

type FileRead =
  | { type: "working_copy"; value: WorkingCopyFileDetail }
  | { type: "checked"; value: FileChangeDetail };

interface PagePosition {
  offset: number;
  cursor?: string;
}

interface ListedPage {
  listing: FileListing;
  query: string;
  position: PagePosition;
  previous: readonly PagePosition[];
}

// ReadRefusal says what a refused read leaves the person able to do with
// the same selection:
//   - ended: its target, its checked commit or the session's access was
//     replaced, so no read of it can succeed again. The workspace then
//     reports the successor, and the pane offers the current source.
//   - changed: the same target changed under the reader (another listing
//     revision, a file that left it, a service between states). Reading the
//     list again can recover; rows and pages of the old listing cannot.
//   - list_missing: the service or its working copy is gone from the target.
//   - failed: any other failure; Refresh retries.
type ReadRefusal = "ended" | "changed" | "list_missing" | "failed";

type ReadOutcome<T> = { ok: true; result: T } | { ok: false; message: string; refusal: ReadRefusal };

const firstPage: PagePosition = { offset: 0 };
const changeKind = { A: "Added", M: "Modified", D: "Deleted", T: "Type changed" } as const;
const notCompared: Record<Exclude<CommittedChanges["state"]["type"], "compared" | "other_branch">, string> = {
  detached: "The copy isn’t on a branch",
  base_not_contained: "The copy’s history doesn’t include the commit this service started from",
  base_missing: "The commit this service started from is no longer in the repository",
};

// ServiceFilesPane replaces one page at a time and keeps a file bound to its
// original listing. When that source becomes unavailable, only new reads stop.
export function ServiceFilesPane({
  selection, builder, available, availability, nextSource, serviceLeft, returnFocusTo, onOpenSource, request, onClose,
}: ServiceFilesPaneProps) {
  const [search, setSearch] = useState("");
  const [page, setPage] = useState<ListedPage>();
  const [selected, setSelected] = useState<string>();
  const [missingPath, setMissingPath] = useState<string>();
  const [file, setFile] = useState<FileRead>();
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<Extract<ReadOutcome<never>, { ok: false }>>();
  const requestRef = useRef<AbortController | null>(null);
  const loadedSelection = useRef<ServiceFilesSelection | null>(null);
  const firstBuilder = useRef<string | undefined>(undefined);
  const opener = useRef<HTMLButtonElement | HTMLInputElement | null>(null);
  const searchInput = useRef<HTMLInputElement | null>(null);
  const nextSourceButton = useRef<HTMLButtonElement | null>(null);
  const heading = useRef<HTMLHeadingElement | null>(null);
  const body = useRef<HTMLDivElement | null>(null);
  const back = useRef<HTMLButtonElement | null>(null);
  const listScrollTop = useRef(0);
  const listUnavailable = failure?.refusal === "list_missing";
  const showingFile = selected !== undefined && !listUnavailable;
  const sourceEnded = failure?.refusal === "ended";
  const sourceReadable = available && !sourceEnded;
  const canRead = sourceReadable && !busy;
  // The rows and pages of a listing the same target replaced are not offered.
  const canReadListing = canRead && failure?.refusal !== "changed";

  const beginRead = useCallback(() => {
    requestRef.current?.abort();
    const controller = new AbortController();
    requestRef.current = controller;
    setBusy(true);
    return controller.signal;
  }, []);

  const openFile = useCallback(async (
    name: string, key: string, listing: FileListing,
    trigger: HTMLButtonElement | HTMLInputElement | null,
  ) => {
    opener.current = trigger;
    listScrollTop.current = body.current?.scrollTop ?? 0;
    const signal = beginRead();
    setFile(undefined);
    setSelected(name);
    const outcome = await readFile(request, selection, listing, key, signal);
    if (signal.aborted) return;
    setBusy(false);
    if (outcome.ok) {
      setFailure(undefined);
      setFile(outcome.result);
    } else {
      setFailure(outcome);
    }
  }, [beginRead, request, selection]);

  const loadPage = useCallback(async (
    query: string, position = firstPage, previous: readonly PagePosition[] = [], lastCheckPath?: string,
  ) => {
    const signal = beginRead();
    setMissingPath(undefined);
    const outcome = await readListing(request, selection, query, position.cursor, signal);
    if (signal.aborted) return;
    setBusy(false);
    if (!outcome.ok) {
      setFailure(outcome);
      return;
    }
    const listing = outcome.result;
    if (listing.type === "working_copy") firstBuilder.current ??= listing.value.builder;
    setFailure(undefined);
    setPage({ listing, position, previous, query });
    if (lastCheckPath !== undefined && listing.type === "working_copy") {
      const match = listing.value.last_check_matches.find((entry) => entry.name === lastCheckPath);
      if (match === undefined) setMissingPath(lastCheckPath);
      else void openFile(displayFilePath(match.name), match.key, listing, searchInput.current);
    }
  }, [beginRead, openFile, request, selection]);

  useEffect(() => {
    if (!available || loadedSelection.current === selection) return;
    loadedSelection.current = selection;
    firstBuilder.current = undefined;
    opener.current = null;
    setPage(undefined);
    setSelected(undefined);
    setFile(undefined);
    setSearch("");
    setFailure(undefined);
    const lastCheckPath = selection.source.type === "working_copy" ? selection.source.lastCheckPath : undefined;
    void loadPage("", firstPage, [], lastCheckPath);
  }, [available, loadPage, selection]);

  useEffect(() => () => requestRef.current?.abort(), []);

  // An unavailable source offers no reads, so a refusal of an earlier read
  // no longer applies; the note explains the change.
  useLayoutEffect(() => {
    if (available) return;
    requestRef.current?.abort();
    setBusy(false);
    setFailure((current) => current?.refusal === "ended" || current?.refusal === "changed" ? undefined : current);
  }, [available]);

  useLayoutEffect(() => {
    if (showingFile) {
      back.current?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = 0;
      return;
    }
    if (opener.current === null) return;
    const listAvailable = available && !listUnavailable && missingPath === undefined;
    if (listAvailable) {
      // A row the list no longer offers gives way to search, or to the
      // heading once a refusal ended every read of this selection.
      const rowAvailable = opener.current.isConnected && !opener.current.disabled;
      if (body.current !== null) body.current.scrollTop = listScrollTop.current;
      const searchAvailable = searchInput.current !== null && !searchInput.current.disabled;
      const fallback = failure?.refusal === "ended" || !searchAvailable ? heading.current : searchInput.current;
      (rowAvailable ? opener.current : fallback)?.focus({ preventScroll: true });
    } else {
      if (body.current !== null) body.current.scrollTop = 0;
      const nextAvailable = nextSourceButton.current !== null && !nextSourceButton.current.disabled;
      (nextAvailable ? nextSourceButton.current : heading.current)?.focus({ preventScroll: true });
    }
    opener.current = null;
    // A changed source updates the content in place. Only navigation moves focus.
  }, [showingFile, missingPath]);

  // backToFiles returns to the list already read. A refusal that ended the
  // selection stays beside it and reads nothing; one the same target's change
  // caused reads the current working list again.
  function backToFiles() {
    requestRef.current?.abort();
    setSelected(undefined);
    setFile(undefined);
    setBusy(false);
    if (failure?.refusal === "changed" && available && availability === "available" && selection.source.type === "working_copy") {
      void loadPage(page?.query ?? "");
      return;
    }
    if (failure?.refusal !== "ended" && failure?.refusal !== "changed") setFailure(undefined);
  }

  const listing = page?.listing;
  const live = listing?.type === "working_copy" ? listing.value : undefined;
  const readAt = live === undefined ? undefined : new Date(live.read_at).toLocaleTimeString([], {
    hour: "numeric", minute: "2-digit", second: "2-digit",
  });
  const refresh = sourceReadable && !showingFile && !listUnavailable && missingPath === undefined
    ? () => void loadPage(page?.query ?? "") : undefined;
  const nextLabel = nextSource?.type === "checked" ? "Open checked files" : "Open working files";
  // The title stays in view at any scroll position, so it names earlier files
  // in place. The note gives the reason and the next source. It leads a list,
  // whose rows lose their actions at the same moment; it ends an open file's
  // section, so it never moves the lines the person is reading.
  const title = `${builder}’s ${sourceReadable ? "files" : "earlier files"}`;
  const earlierNote = available ? null : (
    <div className="build-copy-note" role="status">
      {serviceLeft ? "This service is no longer in this build. You’re viewing its earlier files."
        : nextSource?.type === "checked" && selection.source.type === "working_copy"
          ? "Highbay checked this service. You’re viewing the earlier working files."
          : "These files are from an earlier state of this service."}
      {nextSource === undefined || onOpenSource === undefined ? null : <>
        {" "}<LinkButton ref={nextSourceButton} variant="text" availability={availability}
          onClick={() => onOpenSource(nextSource)}>{nextLabel}</LinkButton>
      </>}
    </div>
  );

  return (
    <DetailPane place="side" title={title} returnTo={showingFile ? "files" : "Build"}
      sub={showingFile ? undefined : <>
        {readAt === undefined || live === undefined ? selection.source.type === "checked" ? "Checked files" : "Working files"
          : <time dateTime={live.read_at}>Read at {readAt}</time>}
        {refresh === undefined ? null : <>
          {" · "}
          <LinkButton variant="text" availability={availability} disabled={busy} onClick={refresh}>Refresh</LinkButton>
        </>}
      </>}
      headingRef={heading} bodyRef={body} sourcePositionKey={selected}
      back={showingFile ? { onClick: backToFiles, ref: back } : undefined}
      returnFocusTo={returnFocusTo} onClose={onClose}>
      {showingFile ? null : earlierNote}
      {missingPath === undefined ? null : (
        <div className="build-copy-note">
          <p role="status">Highbay couldn’t match <code>{displayFilePath(missingPath)}</code> to a single current file.</p>
          <LinkButton variant="text" disabled={!canRead} onClick={(event) => {
            opener.current = event.currentTarget;
            setMissingPath(undefined);
          }}>Browse current files</LinkButton>
        </div>
      )}
      <div className="build-copy-files" data-working-copy={live !== undefined || undefined}
        hidden={selected !== undefined || listUnavailable || missingPath !== undefined}>
        {live === undefined || live.builder === firstBuilder.current ? null : (
          <p className="build-copy-note" role="status">Another Builder now works on this service. The list shows its copy.</p>
        )}
        {live === undefined ? null : <CommittedChangesNote committed={live.committed} />}
        {sourceReadable ? (
          <form className="build-copy-search" onSubmit={(event) => {
            event.preventDefault();
            if (canRead && availability === "available") void loadPage(search);
          }}>
            <TextInput ref={searchInput} aria-label="Search files" placeholder="Find a file" maxLength={512}
              value={search} disabled={availability === "unavailable"}
              onChange={(event) => setSearch(event.target.value)} />
            <Button type="submit" variant="secondary" availability={availability} disabled={!canRead}>Search</Button>
          </form>
        ) : page === undefined || page.query === "" ? null : (
          <p className="build-copy-note">Earlier search for <code>{page.query}</code></p>
        )}
        {page === undefined ? null : <FilesPage page={page} available={sourceReadable} availability={availability}
          canRead={canReadListing} loadPage={loadPage} openFile={openFile} clearSearch={() => {
            setSearch("");
            void loadPage("");
          }} />}
      </div>
      {!showingFile ? null : (
        <section className="build-copy-file-detail">
          <h3><code>{selected}</code></h3>
          {file?.type === "working_copy" ? <WorkingCopyFileRead file={file.value} earlier={!sourceReadable} /> : null}
          {file?.type === "checked" ? <FileReviewVersions detail={file.value} name={selected} diffLabel="Checked change" /> : null}
          {earlierNote}
        </section>
      )}
      {busy ? <p role="status">{showingFile ? "Reading this file…" : "Reading files…"}</p> : null}
      {failure === undefined || busy ? null : <p role="status">{failure.message}</p>}
    </DetailPane>
  );
}

// FilesPage presents one bounded page. Its previous positions belong to the
// same search and source as the page that established them.
function FilesPage({ page, available, availability, canRead, loadPage, openFile, clearSearch }: {
  page: ListedPage;
  available: boolean;
  availability: ActionAvailability;
  canRead: boolean;
  loadPage: (query: string, position: PagePosition, previous: readonly PagePosition[]) => Promise<void>;
  openFile: (name: string, key: string, listing: FileListing, opener: HTMLButtonElement) => Promise<void>;
  clearSearch: () => void;
}) {
  const { listing, position, previous, query } = page;
  const { total, files, next_cursor: nextCursor } = listing.value;
  const lastPosition = previous.at(-1);
  if (files.length === 0) {
    return query === "" ? <p>No changed files.</p> : (
      <p>No files match this search.
        {available ? <>{" "}<LinkButton variant="text" availability={availability} disabled={!canRead} onClick={clearSearch}>Clear search</LinkButton></> : null}
      </p>
    );
  }
  const entries = listing.type === "working_copy"
    ? listing.value.files.map((file) => ({ key: file.key, name: file.name, status: workingCopyStatus(file) }))
    : listing.value.files.map((file) => ({ key: file.key, name: file.name, status: changeKind[file.status] }));
  const end = position.offset + files.length;
  return <>
    <FileReviewPager offset={position.offset} shown={files.length} total={total} matching={query !== ""}
      navigation={!available || previous.length === 0 && nextCursor === undefined ? undefined : {
        busy: !canRead,
        availability,
        onPrevious: lastPosition === undefined ? undefined : () => void loadPage(query, lastPosition, previous.slice(0, -1)),
        onNext: nextCursor === undefined ? undefined
          : () => void loadPage(query, { offset: end, cursor: nextCursor }, [...previous, position]),
      }} />
    <FileReviewRows label="Changed files" files={entries} disabled={!canRead} availability={availability}
      onOpen={!available ? undefined : (key, trigger) => {
        const chosen = entries.find((entry) => entry.key === key);
        if (chosen !== undefined) void openFile(chosen.name, key, listing, trigger);
      }} />
  </>;
}

// readListing checks a checked service still points at the selected commit,
// including the interval between opening its row and receiving the first page.
async function readListing(
  request: WorkspaceRequest, { target_id, service_key, source }: ServiceFilesSelection,
  query: string, cursor: string | undefined, signal: AbortSignal,
): Promise<ReadOutcome<FileListing>> {
  if (source.type === "working_copy") {
    const outcome = await request("list_build_working_copy_files", { target_id, service_key, query, cursor }, signal);
    return outcome.ok ? { ok: true, result: { type: "working_copy", value: outcome.result } } : readFailure(outcome);
  }
  const outcome = await request("list_service_commit_files", { target_id, service_key, query, cursor }, signal);
  if (!outcome.ok) return readFailure(outcome);
  if (outcome.result.commit !== source.commit) {
    return { ok: false, refusal: "ended", message: "Highbay checked a newer version of this service. Reopen its files from Build." };
  }
  return { ok: true, result: { type: "checked", value: outcome.result } };
}

// readFile uses the listing's own identity rather than the latest service state.
async function readFile(
  request: WorkspaceRequest, { target_id, service_key }: ServiceFilesSelection,
  listing: FileListing, file: string, signal: AbortSignal,
): Promise<ReadOutcome<FileRead>> {
  if (listing.type === "working_copy") {
    const outcome = await request("get_build_working_copy_file", {
      target_id, service_key, revision: listing.value.revision, file,
    }, signal);
    return outcome.ok ? { ok: true, result: { type: "working_copy", value: outcome.result } } : readFailure(outcome);
  }
  const outcome = await request("get_service_commit_file", { target_id, service_key, commit: listing.value.commit, file }, signal);
  return outcome.ok ? { ok: true, result: { type: "checked", value: outcome.result } } : readFailure(outcome);
}

// readFailure names what a refused read leaves possible (ReadRefusal). A
// newer target leaves what was already read in place: Build offers its
// current source once it reads the new target.
function readFailure(failure: Failure): Extract<ReadOutcome<never>, { ok: false }> {
  const name = failure.body?.name;
  if (name === "target_changed") {
    return { ok: false, refusal: "ended", message: "The build changed. Reopen files from Build." };
  }
  const refusal: ReadRefusal = failure.status === 403 ? "ended"
    : name === "not_found" ? "list_missing"
    : name === "conflict" || name === "working_copy_file_missing" || name === "service_commit_file_missing" ||
      name === "service_not_checked" || name === "service_not_in_progress" ? "changed"
    : "failed";
  return { ok: false, message: failure.message, refusal };
}

// CommittedChangesNote explains why the working list has only uncommitted changes.
function CommittedChangesNote({ committed }: { committed: CommittedChanges }) {
  const { state } = committed;
  if (state.type === "compared") return null;
  return (
    <p className="build-copy-note">
      {state.type === "other_branch"
        ? <>The copy is on branch <code>{state.value.name}</code>, not this service’s branch</>
        : notCompared[state.type]}, so the list shows only changes that aren’t committed.
    </p>
  );
}

// workingCopyStatus keeps the change kind and its Git version together in each row.
function workingCopyStatus(file: WorkingCopyFile): string {
  const { committed_status: committed, index_status: index, worktree_status: worktree } = file;
  const statuses = committed === " " ? [] : [`${changeKind[committed]} · committed`];
  // Git also encodes unresolved pairs as AA (both added) and DD (both deleted).
  if (index === "U" || worktree === "U" || (index === worktree && (index === "A" || index === "D"))) {
    statuses.push("Merge conflict");
  } else if (index === "?" || worktree === "?") {
    statuses.push("Untracked");
  } else if (index === worktree && index !== " ") {
    statuses.push(`${changeKind[index]} · staged and unstaged`);
  } else {
    if (index !== " ") statuses.push(`${changeKind[index]} · staged`);
    if (worktree !== " ") statuses.push(`${changeKind[worktree]} · unstaged`);
  }
  return statuses.join(", ");
}

// WorkingCopyFileRead shows one current version or comparison at a time.
function WorkingCopyFileRead({ file, earlier }: { file: WorkingCopyFileDetail; earlier: boolean }) {
  const tabs: [FileReviewTab, ...FileReviewTab[]] = [{
    id: "current", label: earlier ? "Earlier working copy" : "Current",
    content: <FileVersion name={file.file.name} version={file.current} absent="The file isn’t in the copy." />,
  }];
  if (file.committed.content.type === "compared" && file.committed.content.value.content.type !== "unchanged") {
    tabs.push({
      id: "committed", label: "Committed",
      content: <FileComparison label="Committed since this service started" patch={file.committed.content.value} />,
    });
  }
  if (file.index.type === "resolved") {
    const { staged, unstaged } = file.index.value;
    if (staged.content.type !== "unchanged") {
      tabs.push({
        id: "staged", label: "Staged", content: <FileComparison label="Staged, not committed" patch={staged} />,
      });
    }
    if (unstaged.content.type !== "unchanged") {
      tabs.push({
        id: "unstaged", label: "Unstaged", content: <FileComparison label="Not staged" patch={unstaged} />,
      });
    }
  }
  return <>
    {file.index.type === "unresolved" ? (
      <p>The file has an unresolved merge conflict. Resolve it to compare staged and unstaged changes.</p>
    ) : null}
    <FileReviewTabs tabs={tabs} />
  </>;
}
