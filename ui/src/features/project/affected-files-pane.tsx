// Discover's evidence pane keeps one page of paths and the file opened from it.
import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { Button, DetailPane, FileReviewPager, FileReviewRows, Select, TextInput, type FileReviewEntry } from "../../ui";
import { displayFilePath } from "../../domain/file-paths";
import type { Failure, Outcome, Transport } from "../../transport";
import type { RepositoryFindingFile, ServiceImportFile, ServiceImportRule } from "../../types";
import type { WorkspaceActionAvailability } from "../../workspace-route";
import { RepositoryFindingSource, unavailableFindingSource } from "./repository-finding-files";
import { ServiceImportSource } from "./service-import-files";

// AffectedFileOpening records whether the owner opened the list or a concrete example.
export type AffectedFileOpening = { kind: "list" } | { kind: "file"; path: string };

// affectedFilesFallbackSelectors prefers a marked check destination inside the
// opener's main stage and falls back to an already-focusable heading in that
// same stage only when no marked destination survives (for example while a
// pending service check, migration, or baseline repair replaces Discover's
// import review).
const affectedFilesFallbackSelectors = ["[data-check-destination]", "h1[tabindex='-1'], h2[tabindex='-1']"] as const;

// AffectedFilesSelection holds the exact finding or baseline check that the opener named.
// opener and fallbackFocus are DOM focus destinations used when the pane closes
// and are excluded from affectedFilesKey.
export type AffectedFilesSelection = {
  opening: AffectedFileOpening;
  opener: HTMLButtonElement;
  fallbackFocus?: React.RefObject<HTMLElement | null>;
} & (
  | { kind: "finding"; selection: string; title: string }
  | { kind: "imports"; opID: string; commit: string }
);

// affectedFilesKey remounts the reader when the opener names a new file set
// or example. Its DOM opener is used for focus, independently of identity.
export function affectedFilesKey(selection: AffectedFilesSelection): string {
  const scope = selection.kind === "finding" ? [selection.selection] : [selection.opID, selection.commit];
  return JSON.stringify([selection.kind, ...scope, selection.opening]);
}

// FileSearch states the requested page and the filters its cursor belongs to.
interface FileSearch {
  query: string;
  category?: ServiceImportRule["category"];
  cursor?: string;
}

// FilePage presents a single server-owned page and the rules available for the check.
interface FilePage {
  files: FileReviewEntry[];
  rules: readonly ServiceImportRule[];
  offset: number;
  total: number;
  previous_cursor?: string;
  next_cursor?: string;
}

// AffectedFilesPane reads the finding or check selected by Discover. Opening a
// file keeps the applied page mounted, so Back restores the row and its scroll position.
export function AffectedFilesPane({ selection, request, actionAvailability, onClose, onRecheck }: {
  selection: AffectedFilesSelection;
  request: Transport;
  actionAvailability: WorkspaceActionAvailability;
  onClose: () => void;
  onRecheck: () => void;
}) {
  const direct = selection.opening.kind === "file";
  const [search, setSearch] = useState<FileSearch>({ query: "" });
  const [draft, setDraft] = useState("");
  const [page, setPage] = useState<{ applied: FileSearch; value: FilePage }>();
  const [failure, setFailure] = useState<{ requested: FileSearch; failure: Failure }>();
  const [file, setFile] = useState(selection.opening.kind === "file" ? selection.opening.path : undefined);
  const body = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const recoverList = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLButtonElement | null>(null);
  const listPosition = useRef(0);
  const ruleID = useId();
  const loadFailure = failure?.requested === search ? failure.failure : undefined;
  const stale = loadFailure !== undefined && staleEvidence(loadFailure);
  const loading = !direct && page?.applied !== search && loadFailure === undefined;
  const visible = stale ? undefined : page;
  const searchLabel = selection.kind === "finding" ? "Find a path" : "Find a file";
  const recovery = selection.kind === "finding" ? onRecheck : onClose;
  const recoveryLabel = selection.kind === "finding" ? "Check again" : "Back to Discover";
  const invalidatePage = useCallback((error: Failure) => {
    setFailure({ requested: search, failure: error });
  }, [search]);

  useEffect(() => {
    if (direct) return;
    const controller = new AbortController();
    void readPage(request, selection, search, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) {
        setFailure(undefined);
        setPage({ applied: search, value: result.result });
      } else {
        setFailure({ requested: search, failure: result });
      }
    });
    return () => controller.abort();
  }, [direct, request, search, selection]);

  useLayoutEffect(() => {
    if (body.current === null) return;
    if (file !== undefined) {
      body.current.scrollTop = 0;
      back.current?.focus({ preventScroll: true });
    } else if (row.current !== null) {
      const restore = row.current.isConnected ? row.current : recoverList.current;
      body.current.scrollTop = row.current.isConnected ? listPosition.current : 0;
      restore?.focus({ preventScroll: true });
      row.current = null;
    }
  }, [file]);

  // A newly applied page starts at its header. Back from source takes the
  // separate restoration path above, since that action leaves the page intact.
  useLayoutEffect(() => {
    if (file === undefined && body.current !== null) body.current.scrollTop = 0;
  }, [page]);

  function apply(query: string, category = page?.applied.category) {
    setSearch({ query, category });
  }

  function openFile(path: string, opener: HTMLButtonElement) {
    row.current = opener;
    listPosition.current = body.current?.scrollTop ?? 0;
    setFile(path);
  }

  return <DetailPane place="side" title={file === undefined
    ? selection.kind === "finding" ? selection.title : "Affected files"
    : displayFilePath(file)}
    returnTo={file === undefined || direct ? "Discover"
      : selection.kind === "finding" ? "affected paths" : "affected files"}
    returnFocusTo={selection.opener} fallbackFocusTo={selection.fallbackFocus}
    fallbackFocusSelectors={affectedFilesFallbackSelectors} bodyRef={body} sourcePositionKey={file} onClose={onClose}
    back={file === undefined || direct ? undefined : { ref: back, onClick: () => setFile(undefined) }}>
    {direct ? null : <div className="file-review-list" hidden={file !== undefined} aria-busy={loading}>
      {stale ? null : <>
        {visible === undefined || visible.value.rules.length === 0 ? null : (
          <div className="adoption-service-picker">
            <label htmlFor={ruleID}>Rule</label>
            <Select id={ruleID} aria-label="Rule" availability={actionAvailability}
              value={visible.applied.category ?? "all"}
              options={[{ value: "all", label: "All rules" }, ...visible.value.rules.map((rule) => ({
                value: rule.category,
                label: rule.policy + " (" + rule.total.toLocaleString() + ")",
              }))]}
              onValueChange={(value) => setSearch({
                query: visible.applied.query,
                category: visible.value.rules.find((rule) => rule.category === value)?.category,
              })} />
          </div>
        )}
        <form className="discover-file-search" onSubmit={(event) => {
          event.preventDefault();
          if (actionAvailability === "available") apply(draft);
        }}>
          <TextInput ref={input} aria-label={searchLabel} placeholder={searchLabel} maxLength={512}
            value={draft} disabled={actionAvailability === "unavailable"} onChange={(event) => setDraft(event.target.value)} />
          <Button type="submit" variant="secondary" availability={actionAvailability}>Search</Button>
        </form>
        {visible !== undefined && visible.applied.query !== "" ? (
          <Button variant="secondary" availability={actionAvailability} onClick={() => {
            setDraft("");
            apply("");
            input.current?.focus({ preventScroll: true });
          }}>Clear search</Button>
        ) : null}
      </>}
      {loading ? <p role="status">Loading affected files…</p> : null}
      {loadFailure === undefined ? null : <>
        <p className="workspace-error" role="alert">{loadFailure.message}</p>
        <Button ref={recoverList} variant="secondary" availability={actionAvailability}
          onClick={stale ? recovery : () => setSearch({ ...search })}>{stale ? recoveryLabel : "Try again"}</Button>
      </>}
      {visible === undefined ? null : visible.value.total === 0 ? (
        <p role="status">No {selection.kind === "finding" ? "paths" : "files"} match {visible.applied.query === "" ? "this rule" : "this search"}.</p>
      ) : <>
        <FileReviewPager offset={visible.value.offset} shown={visible.value.files.length}
          total={visible.value.total} matching={visible.applied.query !== ""} unit={selection.kind === "finding" ? "path" : "file"}
          navigation={visible.value.previous_cursor === undefined && visible.value.next_cursor === undefined ? undefined : {
            busy: loading,
            availability: actionAvailability,
            onPrevious: visible.value.previous_cursor === undefined ? undefined
              : () => setSearch({ ...visible.applied, cursor: visible.value.previous_cursor }),
            onNext: visible.value.next_cursor === undefined ? undefined
              : () => setSearch({ ...visible.applied, cursor: visible.value.next_cursor }),
          }} />
        {visible.value.files.some((file) => file.nonRegular) ? (
          <p className="adoption-baseline-copy">{unavailableFindingSource}</p>
        ) : null}
        <FileReviewRows label={selection.kind === "finding" ? "Affected paths" : "Affected files"}
          files={visible.value.files} disabled={loading} availability={actionAvailability} onOpen={openFile} />
      </>}
    </div>}
    {file === undefined ? null : <AffectedSource key={file} path={file} selection={selection}
      request={request} availability={actionAvailability} recovery={recovery} recoveryLabel={recoveryLabel} onStale={invalidatePage} />}
  </DetailPane>;
}

// AffectedSource reads only the selected file and discards completion after
// the owner returns to the list, closes the pane, or opens a different check.
function AffectedSource({ path, selection, request, availability, recovery, recoveryLabel, onStale }: {
  path: string;
  selection: AffectedFilesSelection;
  request: Transport;
  availability: WorkspaceActionAvailability;
  recovery: () => void;
  recoveryLabel: string;
  onStale: (failure: Failure) => void;
}) {
  const [attempt, setAttempt] = useState(0);
  const [state, setState] = useState<Outcome<RepositoryFindingFile | ServiceImportFile>>();
  useEffect(() => {
    const controller = new AbortController();
    const read = selection.kind === "finding"
      ? request("get_repository_finding_file", { selection: selection.selection, path }, controller.signal)
      : request("get_service_import_file", { op_id: selection.opID, commit: selection.commit, path }, controller.signal);
    void read.then((result) => {
      if (controller.signal.aborted) return;
      if (!result.ok && staleEvidence(result)) onStale(result);
      setState(result);
    });
    return () => controller.abort();
  }, [attempt, onStale, path, request, selection]);
  if (state === undefined) return <p role="status">Loading file…</p>;
  if (state.ok) return "version" in state.result
    ? <RepositoryFindingSource file={state.result} /> : <ServiceImportSource file={state.result} />;
  const stale = staleEvidence(state);
  return <div className="adoption-file-content">
    <p className="workspace-error" role="alert">{state.message}</p>
    <Button variant="secondary" availability={availability} onClick={stale ? recovery : () => {
      setState(undefined);
      setAttempt(attempt + 1);
    }}>{stale ? recoveryLabel : "Try again"}</Button>
  </div>;
}

// readPage translates the two owner-authorized HTTP results to the same list
// controls while keeping rule counts and file identities supplied by the server.
async function readPage(request: Transport, selection: AffectedFilesSelection, search: FileSearch, signal: AbortSignal): Promise<Outcome<FilePage>> {
  const query = search.query === "" ? undefined : search.query;
  if (selection.kind === "finding") {
    const result = await request("list_repository_finding_files", {
      selection: selection.selection, query, cursor: search.cursor,
    }, signal);
    return result.ok ? {
      ok: true,
      result: {
        ...result.result, rules: [],
        files: result.result.files.map(({ path, regular }) => ({
          key: path, name: displayFilePath(path), nonRegular: !regular, status: regular ? undefined : "Unavailable",
        })),
      },
    } : result;
  }
  const result = await request("list_service_import_files", {
    op_id: selection.opID, commit: selection.commit, query, category: search.category, cursor: search.cursor,
  }, signal);
  if (!result.ok) return result;
  const names = new Map(result.result.rules.map((rule) => [rule.category, rule.policy]));
  return {
    ok: true,
    result: {
      ...result.result,
      files: result.result.files.map(({ path, categories }) => ({
        key: path, name: displayFilePath(path), detail: categories.map((category) => names.get(category)).join(" · "),
      })),
    },
  };
}

// staleEvidence identifies readings whose owner can no longer serve the selected finding or check.
function staleEvidence(failure: Failure): boolean {
  return failure.status === 404 || failure.status === 409;
}
