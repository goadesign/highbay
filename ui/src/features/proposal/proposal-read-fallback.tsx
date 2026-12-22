// A proposal recovery view keeps the exact question and its unsent answer available.
import { useId, useState, type ReactNode } from "react";
import type { StudioSnapshot } from "../../types";
import { Button, FlowTimeline, Icon, StageLead, StageRail, WorkspaceStage } from "../../ui";
import type { EarlierRequestStates } from "../../domain/earlier-requests";
import type { WorkspaceAddress } from "../../domain/journey";
import type { SubjectReadFailure } from "../../workspace-route";
import { EarlierRequestGroups, earlierRequestKindLabels } from "./earlier-request-blockers";
import type { UnsentProposalAnswer } from "./proposal-answer-drafts";
import { UnsentAnswerQuote } from "./unsent-answer";

// ProposalVersionNotice gives a person editing an older proposal a way to open the new one.
export function ProposalVersionNotice({ onReview }: { onReview: () => void }) {
  return (
    <div className="workspace-actions">
      <Button variant="primary" onClick={onReview}>Review updated proposal</Button>
    </div>
  );
}

// ProposalReadFallback keeps a saved answer accessible when its original form is unavailable.
export function ProposalReadFallback({
  error, failure, answers, notice, receipt, earlierDesign, decisionKey, earlierRequests, onNavigate, onRetry, openCurrent, onAsk,
}: {
  error: string | null;
  // failure is the typed kind of a failed read: an unreadable request is named
  // by error alone, and a server fault keeps error behind Technical details.
  failure?: SubjectReadFailure;
  answers: readonly UnsentProposalAnswer[];
  notice?: ReactNode;
  receipt?: ReactNode;
  earlierDesign?: StudioSnapshot;
  decisionKey?: string;
  // earlierRequests sorts what the design that failed to read builds on; the
  // view names only the requests this workspace read cannot open or list,
  // without saying they caused the failure.
  earlierRequests?: Pick<EarlierRequestStates, "unreadable" | "missing">;
  onNavigate: (address: WorkspaceAddress) => void;
  onRetry?: () => void;
  openCurrent?: { label: string; open: () => void };
  onAsk?: () => void;
}) {
  const headingID = useId();
  const unreadableID = useId();
  const unlistedID = useId();
  const detailsID = useId();
  const [detailsOpen, setDetailsOpen] = useState(false);
  const unavailable = earlierRequests === undefined ? [] : [
    { id: unreadableID, label: earlierRequestKindLabels.unreadable, requests: earlierRequests.unreadable },
    { id: unlistedID, label: earlierRequestKindLabels.missing,
      requests: earlierRequests.missing.map((request) => ({ ...request, address: null })) },
  ];
  const question = earlierDesign?.decisions.find((item) => item.key === decisionKey);
  const flow = question === undefined ? undefined : earlierDesign?.flows.find((item) => item.key === question.flow_key);
  const single = answers.length === 1 ? answers[0] : undefined;
  const draftHeading = notice === undefined || single === undefined ? undefined :
    single.question ?? (single.decisionKey === decisionKey ? question?.prompt : undefined);
  const noticeHeading = draftHeading ?? (answers.length === 0 ? question?.prompt ?? "Review the new proposal" :
    answers.length === 1 ? "Your unsent answer" : "Your unsent answers");
  return (
    <WorkspaceStage layout={flow === undefined ? "solo" : "split"}>
      <StageLead>
        {notice !== undefined ? (
          <h1 id={draftHeading === undefined ? undefined : headingID}>{noticeHeading}</h1>
        ) : error === null ? <p>Opening request…</p> : failure?.kind === "unreadable" ? <h1>{error}</h1> : (
          <>
            <h1>Could not read the design for this request.</h1>
            {failure?.kind !== "fault" ? <p role="alert">{error}</p> : (
              <div className="proposal-read-details">
                <Button variant="ghost" aria-controls={detailsID} aria-expanded={detailsOpen}
                  onClick={() => setDetailsOpen(!detailsOpen)}>
                  <Icon name="chevron" />
                  Technical details
                </Button>
                <pre id={detailsID} className="adoption-output-pre" tabIndex={0} hidden={!detailsOpen}>{error}</pre>
              </div>
            )}
            {unavailable.every(({ requests }) => requests.length === 0) ? null : (
              <div className="proposal-agreement-earlier">
                <p className="proposal-agreement-note">Earlier requests this design builds on:</p>
                <EarlierRequestGroups groups={unavailable} onNavigate={onNavigate} />
              </div>
            )}
          </>
        )}
        {receipt}
        {answers.map((answer, index) => {
          const ownHeading = draftHeading === undefined && answer.question !== undefined ? headingID + "-" + index : undefined;
          return (
            <section className="proposal-section unsent-answer" key={answer.key}>
              {ownHeading === undefined ? null : <h2 id={ownHeading}>{answer.question}</h2>}
              <UnsentAnswerQuote words={answer.words} describedBy={draftHeading === undefined ? ownHeading : headingID}
                caption={draftHeading !== undefined || notice === undefined ? "Unsent answer" : undefined} />
            </section>
          );
        })}
        {notice}
        {onRetry === undefined ? null : (
          <div className="workspace-actions">
            <Button variant="primary" onClick={onRetry}>Retry</Button>
            {openCurrent === undefined ? null : <Button variant="secondary" onClick={openCurrent.open}>{openCurrent.label}</Button>}
            {onAsk === undefined ? null : <Button variant="ghost" onClick={onAsk}>Ask the Architect</Button>}
          </div>
        )}
      </StageLead>
      {flow === undefined ? null : (
        <StageRail title="This is about">
          <FlowTimeline flow={flow} activeStepKey={question?.step_key} />
        </StageRail>
      )}
    </WorkspaceStage>
  );
}
