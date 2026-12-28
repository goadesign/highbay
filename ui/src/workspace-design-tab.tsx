// WorkspaceDesignTab renders one proposal revision's design tabs (Overview,
// Architecture, Contracts, Goa source, Design doc) and, while the
// independent review is open over the Architecture tab, the review record
// pane beside it. The stage body chooses this view when the address names a
// design tab of a proposal revision; every other stage view stays there.
import React, { useRef } from "react";
import { InspectView } from "./features/inspect/inspect-view";
import type { DocumentEditing } from "./features/inspect/design-document";
import { ReviewRecordContent, reviewRecordSubtitle } from "./features/proposal/review-record";
import { Button, DetailPane, TechnicalDetails, WorkspaceStage, type AgreedDiagramExport } from "./ui";
import type { DesignPosition, WorkspaceAddress } from "./domain/journey";
import type { designReloadNotice, SubjectReadError } from "./domain/subject-read";
import type { StudioSnapshot } from "./types";
import type { Transport } from "./transport";

// CurrentDesignReadState shows progress or recovery while Current design has no readable snapshot.
export function CurrentDesignReadState({ error, reload, disabled, onRefresh }: {
  error: SubjectReadError | null;
  reload: ReturnType<typeof designReloadNotice>;
  disabled: boolean;
  onRefresh: () => void;
}) {
  if (error === null) return <WorkspaceStage><p role="status">Opening Current design…</p></WorkspaceStage>;
  return <WorkspaceStage>
    <h1>Current design could not be opened</h1>
    <p role="alert">{reload?.message ?? error.message}</p>
    {reload === undefined
      ? <Button variant="primary" onClick={onRefresh} disabled={disabled}>Retry</Button>
      : <TechnicalDetails output={reload.details} />}
  </WorkspaceStage>;
}

// WorkspaceDesignTabProps are the inputs the stage body already holds for the
// selected proposal design: the snapshot and its tab position, the question
// and navigation callbacks, and the independent-review open state.
export interface WorkspaceDesignTabProps {
  request: Transport;
  onRefresh: () => void;
  snapshot: StudioSnapshot;
  position: DesignPosition;
  // openDecisionKeys names decisions with an unanswered question to open
  // on arrival; saved revisions pass none.
  openDecisionKeys?: ReadonlySet<string>;
  onNavigate: (address: WorkspaceAddress) => void;
  reviewOpen: boolean;
  onToggleReview: () => void;
  documentEditing?: DocumentEditing;
  documentHistory?: React.ReactNode;
  notice?: React.ReactNode;
  commitStart?: React.ReactNode;
  reviewRecovery?: React.ReactNode;
  historical: boolean;
  exportAgreed?: AgreedDiagramExport;
  onQuestion: (position: Extract<DesignPosition, { kind: "document" | "contracts" }>, subject: string) => void;
  subject: { title: string; changeID: string; revision: string; saved?: true; latestRevision?: string };
}

// WorkspaceDesignTab shows the design tabs for the revision named in
// subject. While reviewOpen is true and the Architecture tab is showing,
// the independent review record opens over the diagram; choosing a linked
// question in the record closes the review and navigates to it.
export function WorkspaceDesignTab({
  request, onRefresh, snapshot, position, openDecisionKeys, onNavigate,
  reviewOpen, onToggleReview, documentEditing, documentHistory, notice, commitStart, reviewRecovery,
  historical, exportAgreed, onQuestion, subject,
}: WorkspaceDesignTabProps) {
  const activeTab = useRef<HTMLAnchorElement>(null);
  const openReviewDecision = (key: string | undefined) => {
    onToggleReview();
    if (key !== undefined) {
      onNavigate({
        kind: "change", id: subject.changeID,
        proposal: { revision: subject.revision, saved: subject.saved, decision: key },
      });
    }
  };
  return (
    <>
      <InspectView
        request={request} onRefresh={onRefresh}
        snapshot={snapshot}
        position={position}
        openDecisionKeys={openDecisionKeys}
        onNavigate={onNavigate}
        reviewOpen={reviewOpen}
        documentEditing={documentEditing}
        documentHistory={documentHistory}
        notice={notice}
        designNotices={commitStart == null && reviewRecovery == null ? undefined : <>{commitStart}{reviewRecovery}</>}
        historical={historical}
        exportAgreed={exportAgreed}
        onQuestion={onQuestion}
        subject={subject}
        activeTabRef={activeTab}
      />
      {reviewOpen && position.kind === "architecture" ? (
        <DetailPane place="overlay" title="Independent review" returnTo="the design"
          sub={reviewRecordSubtitle(snapshot)}
          returnFocusTo={activeTab} onClose={onToggleReview}>
          <ReviewRecordContent snapshot={snapshot} onOpenLinkedQuestion={openReviewDecision} />
        </DetailPane>
      ) : null}
    </>
  );
}
