// Before Agreement, show any root go.mod or go.sum changes a proposal would
// apply, reading each file diff on demand in the proposal's shared side pane.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button, DetailPane, FileReviewVersions, LinkButton, PillSwitch } from "../../ui";
import type { FileChangeDetail, GetProposalDependencyFileRequest, StudioSnapshot } from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";

// ProposalDependencyChanges is the generated comparison summary on StudioSnapshot.
export type ProposalDependencyChanges = StudioSnapshot["dependency_changes"];

// DependencyFileName identifies one root module manifest returned by a comparison.
type DependencyFileName = GetProposalDependencyFileRequest["file"];

// DependencyFileRead tracks the current on-demand read of one manifest diff.
type DependencyFileRead =
  | { kind: "loading" }
  | { kind: "ready"; file: DependencyFileName; detail: FileChangeDetail }
  | { kind: "failed"; file: DependencyFileName; message: string; recovery: "reopen" | "retry" | "none" };

// dependencyReviewLinkLabel names the exact changed root manifest files.
function dependencyReviewLinkLabel(files: readonly DependencyFileName[]): string {
  if (files.length === 1) return `View ${files[0]} changes`;
  return `View ${files[0]} and ${files[1]} changes`;
}

// ProposalDependencyReview stays completely quiet when a proposal leaves
// go.mod and go.sum unchanged, renders one text link beside Agreement naming
// the changed file(s), and opens the shared side DetailPane to inspect Diff,
// Before, and After versions without disturbing unsaved proposal choices.
export function ProposalDependencyReview({
  changeID, revision, changes, active, hideUnavailableNote = false, onOpen, onClose, onRefreshProposal, request,
}: {
  changeID: string;
  revision: string;
  changes: ProposalDependencyChanges;
  active: boolean;
  hideUnavailableNote?: boolean;
  onOpen: () => void;
  onClose: () => void;
  onRefreshProposal?: () => void;
  request: WorkspaceRequest;
}) {
  const files: readonly DependencyFileName[] = changes?.kind === "compared" ? changes.files : [];
  const [opener, setOpener] = useState<HTMLButtonElement>();
  const [selectedFile, setSelectedFile] = useState<DependencyFileName>();
  const [attempt, setAttempt] = useState(0);
  const [read, setRead] = useState<DependencyFileRead>({ kind: "loading" });
  const body = useRef<HTMLDivElement | null>(null);
  const currentFile: DependencyFileName | undefined =
    selectedFile !== undefined && files.includes(selectedFile) ? selectedFile : files[0];
  const open = active && opener !== undefined && currentFile !== undefined;

  // Read only the selected manifest while the side pane is open; switching
  // files or closing the pane aborts any in-flight request.
  useEffect(() => {
    if (!open || currentFile === undefined) return;
    const controller = new AbortController();
    void request("get_proposal_dependency_file", {
      change_id: changeID,
      request_revision: revision,
      file: currentFile,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) {
        setRead({ kind: "ready", file: currentFile, detail: result.result });
        return;
      }
      const stale = result.status === 409 || result.body?.name === "conflict" ||
        result.status === 404 || result.body?.name === "not_found";
      const recovery = stale ? "reopen"
        : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
      setRead({ kind: "failed", file: currentFile, message: result.message, recovery });
    });
    return () => controller.abort();
  }, [request, changeID, revision, open, currentFile, attempt]);

  // Reset the side pane scroll to the top when switching between manifests.
  useLayoutEffect(() => {
    if (open && body.current !== null) body.current.scrollTop = 0;
  }, [open, currentFile]);

  if (changes === undefined) return null;
  if (changes.kind === "unavailable") {
    return hideUnavailableNote ? null : (
      <div className="proposal-agreement-note proposal-agreement-reason">
        <span role="status">{changes.reason}</span>
        {!changes.can_retry || onRefreshProposal === undefined ? null : (
          <LinkButton variant="text" onClick={onRefreshProposal}>Try again</LinkButton>
        )}
      </div>
    );
  }
  if (files.length === 0 || currentFile === undefined) return null;

  return (
    <div className="workspace-actions">
      <LinkButton variant="text" onClick={(event) => {
        if (open) return;
        setRead({ kind: "loading" });
        setAttempt((count) => count + 1);
        setOpener(event.currentTarget);
        onOpen();
      }}>
        {dependencyReviewLinkLabel(files)}
      </LinkButton>
      {!open ? null : (
        <DetailPane
          place="side"
          title={currentFile}
          sub="Dependency changes"
          returnTo="the proposal"
          returnFocusTo={opener}
          bodyRef={body}
          sourcePositionKey={`${changeID}:${revision}:${currentFile}`}
          onClose={() => {
            setOpener(undefined);
            onClose();
          }}
        >
          <div className="file-review-list" aria-busy={read.kind === "loading"}>
            {files.length < 2 ? null : (
              <PillSwitch
                label="Dependency files"
                options={files.map((file) => ({
                  key: file,
                  label: file,
                  selected: file === currentFile,
                  onSelect: () => {
                    if (file === currentFile) return;
                    setRead({ kind: "loading" });
                    setSelectedFile(file);
                  },
                }))}
              />
            )}
            {read.kind === "loading" ? (
              <p role="status">Loading {currentFile} changes…</p>
            ) : read.kind === "failed" ? (
              <>
                <p role="alert">{read.message}</p>
                {read.recovery === "reopen" ? (
                  onRefreshProposal === undefined ? null : (
                    <Button variant="secondary" onClick={onRefreshProposal}>
                      Reopen current proposal
                    </Button>
                  )
                ) : read.recovery === "retry" ? (
                  <Button variant="secondary" onClick={() => {
                    setRead({ kind: "loading" });
                    setAttempt((count) => count + 1);
                  }}>
                    Try again
                  </Button>
                ) : null}
              </>
            ) : (
              <FileReviewVersions
                key={`${changeID}:${revision}:${read.file}`}
                detail={read.detail}
                name={read.file}
              />
            )}
          </div>
        </DetailPane>
      )}
    </div>
  );
}
