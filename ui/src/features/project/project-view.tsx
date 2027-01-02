// This view presents the project changes and workspace reference.
import React, { useLayoutEffect } from "react";
import {
  Button, Icon, RetryReadButton, StageLead, UnreadableState, WorkspaceLink, WorkspaceStage, WorkspaceWriteButton,
  restoreWorkReadingPlace,
} from "../../ui";
import { deliveryRowLabel } from "../../domain/adoption";
import { architectRefreshRecovery, drawingReviewStep, pendingDrawingReviewTitles } from "../../domain/drawing-review";
import { changeRevisionKey, type WorkspaceAddress } from "../../domain/journey";
import { baselineRepairUnderway } from "../../domain/test-repair";
import { hasOwnPage, unreadableRowState } from "../../domain/unreadable-state";
import type { StudioSnapshot, WorkspaceChange, WorkspaceOverview, WorkspaceProposal } from "../../types";
import type { WorkspaceActionAvailability } from "../../workspace-route";

// WorkspaceReference explains the design stages and when the agents need the user.
export function WorkspaceReference({ snapshot }: { snapshot?: StudioSnapshot }) {
  const outcome = snapshot?.flows.flatMap((flow) => flow.steps).find((step) => step.is_outcome);
  const step = snapshot?.flows.find((flow) => flow.steps.length > 0)?.steps[0];
  const example = snapshot?.flows.find((flow) => flow.examples.length > 0)?.examples[0];
  const service = snapshot?.service_contracts.find((item) => item.description !== undefined);
  return (
    <div className="workspace-reference">
      <section>
        <h2>Mapping what happens (Event Storming)</h2>
        <p>You are the domain expert (SME): you set the goals and domain rules, while the agents work through five stages—
          <strong>Outcomes</strong>, <strong>Flows</strong>, <strong>Backward check</strong>,
          <strong> System boundary</strong>, and <strong>Architecture</strong>—before offering a proposal.</p>
        <dl>
          <div><dt>Outcome</dt><dd>A goal from your request. Every complete path through a flow leads to one.
            {outcome === undefined ? null : <em className="reference-example">In this project: “{outcome.summary}”</em>}
          </dd></div>
          <div><dt>Flow</dt><dd>Past-tense events from trigger to outcome, with named branches when conditions differ.
            Steps can run in parallel. A later step waits for each of its prerequisites.
            {step === undefined ? null : <em className="reference-example">In this project: “{step.summary}”</em>}
          </dd></div>
          <div><dt>Walk the design</dt><dd>Rehearse each flow and its cases beside the diagram before agreeing.</dd></div>
          <div><dt>Backward check</dt><dd>Every condition an outcome requires—and what covers it—so missing steps surface before building.</dd></div>
          <div><dt>System boundary</dt><dd>What belongs inside this project versus outside systems you already run or leave out.</dd></div>
          <div><dt>Example</dt><dd>A concrete case with inputs and expected results, used to test the build.
            {example === undefined ? null : <em className="reference-example">In this project: “{example.input} → {example.expect}”</em>}
          </dd></div>
        </dl>
      </section>
      <section>
        <h2>Keeping boundaries clean (Domain-Driven Design)</h2>
        <p>Each project is one system (<strong>Architecture</strong>, in C4 views), split into focused services with strict boundaries.</p>
        <dl>
          <div><dt>Data ownership</dt><dd>Each service owns its stored data; others use its API or event stream instead of sharing a database.
            {service === undefined ? null : <em className="reference-example">In this project: <code>{service.service_key}</code> · “{service.description}”</em>}
          </dd></div>
          <div><dt>Same words everywhere</dt><dd>Terms from your request carry straight into flows, APIs, code, and tests.</dd></div>
        </dl>
      </section>
      <section>
        <h2>When Highbay asks you vs. handles it</h2>
        <dl>
          <div><dt>Question</dt><dd>A choice your request leaves open (behavior, access, or cost). Agreement waits until you decide.</dd></div>
          <div><dt>Assumption</dt><dd>A safe, reversible default picked so you aren’t slowed down. Change any before agreeing.</dd></div>
          <div><dt>Issue</dt><dd>A bug or gap caught by review or testing. Agents repair and recheck implementation issues. Anything that changes your requirements comes back to you.</dd></div>
        </dl>
      </section>
      <section>
        <h2>Agents (separation of duties)</h2>
        <p>Agents coordinate in <strong>Project channel</strong>—open <strong>Agents</strong> to read along, <code>@mention</code> an agent, or open <strong>Terminals</strong>.</p>
        <dl>
          <div><dt>Architect (A)</dt><dd>Drafts flows, architecture, and contracts from your request.</dd></div>
          <div><dt>Skeptic (S)</dt><dd>Reviews the proposal independently; never edits it.</dd></div>
          <div><dt>Builders (B)</dt><dd>Implement one service each against the agreed contracts.</dd></div>
          <div><dt>Tester (T)</dt><dd>Writes tests independently of Builders; Highbay runs verification.</dd></div>
        </dl>
      </section>
    </div>
  );
}

export interface ProjectMergeNotice {
  summary: string;
  branch: string;
  commit: string;
  designDocPath?: string;
  onDismiss: () => void;
}

export interface ProjectTabsHeaderProps {
  projectName: string;
  activeTab: "work" | "design";
  hasCurrentDesign: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
}

// ProjectTabsHeader anchors Project Home (Work) and the committed Current design
// as a fixed full-width header band beneath the global bar so switching tabs
// never shifts the tab strip horizontally or repeats the project title below the bar.
export function ProjectTabsHeader({
  projectName, activeTab, hasCurrentDesign, onNavigate,
}: ProjectTabsHeaderProps) {
  if (!hasCurrentDesign) return <h1 className="highbay-visually-hidden">{projectName}</h1>;
  return (
    <div className="project-header-band">
      <header className="project-head">
        <h1 className="highbay-visually-hidden">{projectName}</h1>
        <nav className="project-tabs" aria-label="Project views">
          <WorkspaceLink
            address={{ kind: "project" }}
            current={activeTab === "work"}
            onNavigate={onNavigate}
          >
            Work
          </WorkspaceLink>
          <WorkspaceLink
            address={{ kind: "project-design" }}
            current={activeTab === "design"}
            onNavigate={onNavigate}
          >
            Current design
          </WorkspaceLink>
        </nav>
      </header>
    </div>
  );
}

// ProjectMergeCheck is Run checks again for one merged group of requests:
// title names the group, and run sends the press for its merge. busy marks
// the press whose reply is outstanding, and disabled a lasting restriction.
export interface ProjectMergeCheck {
  id: string;
  title: string;
  run: () => void;
  availability: WorkspaceActionAvailability;
  busy: boolean;
  disabled: boolean;
}

interface ProjectHomeProps {
  workspace: WorkspaceOverview;
  mergeNotice?: ProjectMergeNotice;
  adoptionPanel?: React.ReactNode;
  adoptionFirst?: boolean;
  composer: React.ReactNode;
  build: React.ReactNode;
  setAside: React.ReactNode;
  discardedRepairs: React.ReactNode;
  mergeChecks: readonly ProjectMergeCheck[];
  // mergeCheckNotice is the notice, naming its merge, for the last press of
  // Run checks again while that merge still offers it.
  mergeCheckNotice?: string;
  onNavigate: (address: WorkspaceAddress, review?: WorkspaceProposal) => void;
  onRetry: () => Promise<unknown>;
  onNewRequest: () => void;
}

const changeStates: Record<WorkspaceChange["state"], string> = {
  brief_saved: "Starting the Architect",
  reading: "Being drafted",
  recheck: "Recheck plan",
  proposal: "Design",
};

// ProjectHome keeps the request at the same position as work bands arrive below it.
export function ProjectHome({
  workspace, mergeNotice, adoptionPanel, adoptionFirst = true,
  composer, build, setAside, discardedRepairs, mergeChecks, mergeCheckNotice, onNavigate, onRetry, onNewRequest,
}: ProjectHomeProps) {
  useLayoutEffect(() => {
    if (workspace.initializing_phase === undefined) restoreWorkReadingPlace();
  });
  const repair = baselineRepairUnderway(workspace.test_repair, workspace.adoption);
  const drawingReviewTitles = pendingDrawingReviewTitles(workspace.designing);
  const architectRecovery = architectRefreshRecovery(workspace.team.roles, workspace.activity)?.kind;
  const request = composer === null ? null : <section className="project-composer-card">{composer}</section>;
  return (
    <WorkspaceStage layout="project" view="project">
      {repair === undefined ? <>
        {adoptionFirst ? adoptionPanel : null}
        {request}
        {adoptionFirst ? null : adoptionPanel}
      </> : (
        <StageLead>
          <h1>Highbay is fixing the failing tests</h1>
          {request}
          {adoptionPanel}
        </StageLead>
      )}
      {workspace.initializing_phase === undefined ? null : <p role="status">{workspace.initializing_phase}</p>}
      {mergeNotice === undefined ? null : (
        <section className="project-merge-notice" role="status" aria-label="Merge confirmation">
          <div className="project-merge-copy">
            <strong>Merged into {mergeNotice.branch}</strong>
            <span>“{mergeNotice.summary}” landed at <code>{mergeNotice.commit.slice(0, 8)}</code>.</span>
          </div>
          <div className="workspace-actions">
            {mergeNotice.designDocPath === undefined ? null : (
              <WorkspaceLink
                variant="accent"
                address={{
                  kind: "project-design",
                  design: { kind: "document", file: mergeNotice.designDocPath, section: "review-and-verification" },
                }}
                onNavigate={onNavigate}
              >
                Read merged design doc <Icon name="arrow" />
              </WorkspaceLink>
            )}
            <Button variant="secondary" onClick={mergeNotice.onDismiss}>Dismiss</Button>
          </div>
        </section>
      )}
      <UnreadableStates states={workspace.unreadable} onNavigate={onNavigate} onRetry={onRetry} onNewRequest={onNewRequest} />
      {discardedRepairs}
      {workspace.designing.length === 0 ? null : <section className="project-band" aria-label="Requests and designs">
        <h2>Requests and designs</h2>
        <ul className="workspace-rows">{workspace.designing.map((change) => {
          const reviewIncomplete = change.review_recovery !== undefined;
          const proposalRequest = workspace.waiting.find(({ request }) => (request.type === "proposal" || request.type === "question") &&
            request.value.change_id === change.change_id && request.value.request_revision === change.request_revision)?.request.type;
          const drawingReview = drawingReviewStep(change.separate_repair, architectRecovery);
          const kept = change.deferral;
          const count = kept?.question_keys.length ?? 0;
          const deliveryState = deliveryRowLabel(change, workspace.adoption, workspace.test_repair, workspace.migration);
          const keptLabel = kept === undefined ? undefined : [
            "Kept for later",
            ...(count === 0 ? [] : [`${count} ${count === 1 ? "question" : "questions"}`]),
            ...(reviewIncomplete
              ? ["Review incomplete"]
              : drawingReview !== undefined
                ? [drawingReview.summary]
                : kept.agreement_ready ? ["Ready to review"] : []),
            ...(deliveryState === undefined ? [] : [deliveryState]),
          ].join(" · ");
          const inOpenBuild = workspace.open_build?.change_id === change.change_id ||
            workspace.open_build?.target_progress?.target.agreements.some((item) => item.change_id === change.change_id) === true;
          // A Work row can open a ready proposal even without a request in Needs you.
          const review = change.state === "proposal" && kept === undefined && !reviewIncomplete &&
            !inOpenBuild && proposalRequest === undefined && drawingReview === undefined
            ? workspace.ready_proposals.find((proposal) => proposal.change_id === change.change_id &&
              proposal.request_revision === change.request_revision)
            : undefined;
          const proposalAction = reviewIncomplete ? "Review incomplete"
            : proposalRequest === "question" ? "Question open"
              : drawingReview !== undefined ? drawingReview.summary
                : proposalRequest === "proposal" ? "Review design" : undefined;
          const rowState = change.state !== "proposal"
            ? deliveryState ?? changeStates[change.state]
            : proposalAction !== undefined
              ? deliveryState !== undefined ? `${proposalAction} · ${deliveryState}` : proposalAction
              : deliveryState ?? "Design";
          const displaySummary = change.request_revision === undefined
            ? drawingReviewTitles.get(change.change_id) ?? change.summary : change.summary;
          return (
            <ProjectChangeRow
              key={change.change_id}
              change={displaySummary === change.summary ? change : { ...change, summary: displaySummary }}
              state={keptLabel ?? rowState}
              kept={kept !== undefined}
              proposalRevision={reviewIncomplete || inOpenBuild || kept !== undefined || drawingReview !== undefined || proposalRequest !== undefined
                ? change.request_revision : undefined}
              review={review}
              onNavigate={onNavigate}
            />
          );
        })}</ul>
      </section>}
      {build}
      {workspace.merged.length === 0 && mergeChecks.length === 0 ? null : <section className="project-band" aria-label="Merged">
        <h2>Merged</h2>
        {workspace.merged.length === 0 ? null : <ul className="workspace-rows">{workspace.merged.map((change) => <ProjectChangeRow key={change.change_id}
          change={change} onNavigate={onNavigate}
          verdictRunID={change.run_id} />)}</ul>}
        {mergeChecks.length === 0 ? null : <div className="workspace-actions">
          {mergeChecks.map(({ id, title, run, availability, busy, disabled }) => <WorkspaceWriteButton key={id} variant="secondary"
            onClick={run} availability={availability} busy={busy} disabled={disabled}>
            Run checks again for {title}
          </WorkspaceWriteButton>)}
        </div>}
        {mergeCheckNotice === undefined ? null : <p role="status">{mergeCheckNotice}</p>}
      </section>}
      {setAside}
    </WorkspaceStage>
  );
}

// ProjectChangeRow opens the current change, the proposal named by its Work
// row, or the exact merged verdict. Opening a review records the return link.
function ProjectChangeRow({ change, state, proposalRevision, review, verdictRunID, kept, onNavigate }: {
  change: Pick<WorkspaceChange, "change_id" | "summary" | "review_recovery">;
  state?: string;
  proposalRevision?: string;
  review?: WorkspaceProposal;
  verdictRunID?: string;
  kept?: boolean;
  onNavigate: (address: WorkspaceAddress, review?: WorkspaceProposal) => void;
}) {
  const revision = review?.request_revision ?? proposalRevision;
  const address: WorkspaceAddress = verdictRunID !== undefined
    ? { kind: "verdict", id: change.change_id, runID: verdictRunID }
    : revision !== undefined
      ? { kind: "change", id: change.change_id, proposal: change.review_recovery === undefined
        ? { revision } : { revision, focus: "review-recovery" } }
      : { kind: "change", id: change.change_id };
  return (
    <li tabIndex={kept ? -1 : undefined}
      data-proposal-reading={review === undefined ? undefined : changeRevisionKey(review)}
      data-proposal-arrival={kept && proposalRevision !== undefined
        ? `deferred:${changeRevisionKey({ change_id: change.change_id, request_revision: proposalRevision })}` : undefined}>
      <WorkspaceLink address={address} proposalLink={review !== undefined} onNavigate={(next) => onNavigate(next, review)}>
        {kept ? <>
          <span className="project-kept-proposal"><strong>{change.summary}</strong><span>{state}</span></span>
          <span className="project-kept-open">Open</span>
        </> : state === undefined ? (
          <strong>{change.summary}</strong>
        ) : <>
          <span className="project-row-body">
            <strong>{change.summary}</strong>
            <span className="project-row-end">{state}</span>
          </span>
          <Icon name="chevron" />
        </>}
      </WorkspaceLink>
    </li>
  );
}

// UnreadableStates keeps what Highbay could not read in view while other
// requests stay usable. A request with a title links to its page. The build
// history and a request without one have no page, so their notice is here.
// Retry now covers the linked rows; a notice has its own button.
function UnreadableStates({ states, onNavigate, onRetry, onNewRequest }: {
  states: WorkspaceOverview["unreadable"];
  onNavigate: (address: WorkspaceAddress) => void;
  onRetry: () => Promise<unknown>;
  onNewRequest: () => void;
}) {
  if (states.length === 0) return null;
  return (
    <section className="project-band" aria-label="Saved data Highbay couldn’t read">
      <ul className="workspace-rows">
        {states.map((state, index) => hasOwnPage(state)
          ? <ProjectChangeRow key={state.change_id} change={state} state={unreadableRowState[state.recovery]} onNavigate={onNavigate} />
          : <li className="workspace-unreadable" key={index}>
              <UnreadableState state={state} onRetry={onRetry} onNewRequest={onNewRequest} />
            </li>)}
      </ul>
      {states.some((state) => hasOwnPage(state) && state.recovery === "retry")
        ? <RetryReadButton variant="ghost" label="Retry now" onRetry={onRetry} /> : null}
    </section>
  );
}
