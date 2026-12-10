// This view presents the project changes, open requests, and workspace reference.
import React from "react";
import { Badge, Button, Icon, LinkButton, WorkspaceLink, WorkspaceStage } from "../../ui";
import { deliveryRowLabel } from "../../domain/adoption";
import { stripLeadingYouMention } from "../../domain/conversation";
import { canRestartErroredRole, formatSenderName } from "../../domain/roles";
import type { WorkspaceAddress } from "../../domain/journey";
import type { StudioSnapshot, TeamRoleState, WorkspaceChange, WorkspaceOverview, WorkspaceAttention } from "../../types";

// WorkspaceReference explains the design stages and when the team needs the user.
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
            address={{ kind: "project-design", design: { kind: "overview" } }}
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

interface ProjectHomeProps {
  workspace: WorkspaceOverview;
  hasCurrentDesign: boolean;
  mergeNotice?: ProjectMergeNotice;
  adoptionPanel?: React.ReactNode;
  adoptionFirst?: boolean;
  composer: React.ReactNode;
  build: React.ReactNode;
  setAside: React.ReactNode;
  mergeChecks: readonly { id: string; title: string; run: () => void; disabled: boolean }[];
  onNavigate: (address: WorkspaceAddress) => void;
  onRetry: () => void;
}

const changeStates: Record<WorkspaceChange["state"], string> = {
  brief_saved: "Starting the Architect",
  reading: "Being drafted",
  proposal: "Design",
};

// ProjectHome shows bands only when they contain real work.
export function ProjectHome({
  workspace, hasCurrentDesign, mergeNotice, adoptionPanel, adoptionFirst = true,
  composer, build, setAside, mergeChecks, onNavigate, onRetry,
}: ProjectHomeProps) {
  if (workspace.designing.length === 0 && workspace.merged.length === 0 &&
    workspace.unreadable.length === 0 && build === null && setAside === null &&
    mergeChecks.length === 0 && mergeNotice === undefined && !hasCurrentDesign) {
    return (
      <WorkspaceStage layout="solo" view="start">
        <div className="workspace-first">
          {workspace.initializing_phase === undefined ? null : <p role="status">{workspace.initializing_phase}</p>}
          {adoptionFirst ? adoptionPanel : null}
          {composer}
          {adoptionFirst ? null : adoptionPanel}
        </div>
      </WorkspaceStage>
    );
  }
  return (
    <WorkspaceStage layout="project" view="project">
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
            <Button variant="ghost" onClick={mergeNotice.onDismiss}>Dismiss</Button>
          </div>
        </section>
      )}
      {adoptionFirst ? adoptionPanel : null}
      <UnreadableChanges changes={workspace.unreadable} onNavigate={onNavigate} onRetry={onRetry} />
      {workspace.designing.length === 0 ? null : <section className="project-band" aria-label="Designing">
        <h2>Designing</h2>
        <ul className="workspace-rows">{workspace.designing.map((change) => {
          const hasQuestion = workspace.waiting.some((item) => item.request.type === "question" && item.request.value.change_id === change.change_id);
          const isReady = workspace.ready_proposals.some((item) => item.change_id === change.change_id);
          const inOpenBuild = workspace.open_build?.change_id === change.change_id ||
            workspace.open_build?.target_progress?.target.agreements.some((item) => item.change_id === change.change_id) === true;
          const rowState = change.state !== "proposal"
            ? deliveryRowLabel(change, workspace.adoption, workspace.test_repair, workspace.migration) ?? changeStates[change.state]
            : hasQuestion ? "Question open" : isReady ? "Review design" : "Design";
          return (
            <ProjectChangeRow
              key={change.change_id}
              change={change}
              state={rowState}
              proposalRevision={inOpenBuild ? change.request_revision : undefined}
              onNavigate={onNavigate}
            />
          );
        })}</ul>
      </section>}
      {build}
      {composer === null ? null : <section className="project-composer-card">{composer}</section>}
      {adoptionFirst ? null : adoptionPanel}
      {workspace.merged.length === 0 && mergeChecks.length === 0 ? null : <section className="project-band" aria-label="Merged">
        <h2>Merged</h2>
        {workspace.merged.length === 0 ? null : <ul className="workspace-rows">{workspace.merged.map((change) => <ProjectChangeRow key={change.change_id}
          change={change} onNavigate={onNavigate}
          verdictRunID={change.run_id} />)}</ul>}
        {mergeChecks.length === 0 ? null : <div className="workspace-actions">
          {mergeChecks.map(({ id, title, run, disabled }) => <Button key={id} variant="secondary" onClick={run} disabled={disabled}>
            Run checks again for {title}
          </Button>)}
        </div>}
      </section>}
      {setAside}
    </WorkspaceStage>
  );
}

// ProjectChangeRow opens the current change, a replacement proposal revision on
// an active build, or its exact merged verdict.
function ProjectChangeRow({ change, state, proposalRevision, verdictRunID, onNavigate }: {
  change: Pick<WorkspaceChange, "change_id" | "summary">;
  state?: string;
  proposalRevision?: string;
  verdictRunID?: string;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const address: WorkspaceAddress = verdictRunID !== undefined
    ? { kind: "verdict", id: change.change_id, runID: verdictRunID }
    : proposalRevision !== undefined
      ? { kind: "change", id: change.change_id, proposal: { revision: proposalRevision } }
      : { kind: "change", id: change.change_id };
  return (
    <li>
      <WorkspaceLink address={address} onNavigate={onNavigate}>
        <strong>{change.summary}</strong>
        {state === undefined ? null : <span className="project-row-end">{state} <Icon name="chevron" /></span>}
      </WorkspaceLink>
    </li>
  );
}

// NeedsYou renders the same saved requests the workspace bar counts.
export function NeedsYou({
  projectName, workspace, activeBuild, disconnected, disabled = false,
  serviceTitles, singleServiceKey, restartingHandle = null, restartErrorHandle = null,
  restartErrorMessage = null, onNavigate, onOpenAgent, onFocusAgent, onRestartAgent,
  onOpenChannel, onRetry,
}: {
  projectName: string;
  workspace: WorkspaceOverview;
  activeBuild?: { title: string; address: WorkspaceAddress; progress: string };
  disconnected: boolean;
  disabled?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  restartingHandle?: string | null;
  restartErrorHandle?: string | null;
  restartErrorMessage?: string | null;
  onNavigate: (address: WorkspaceAddress) => void;
  onOpenAgent: (role: TeamRoleState) => void;
  onFocusAgent?: (role: TeamRoleState) => void;
  onRestartAgent?: (role: TeamRoleState) => void;
  onOpenChannel: (messageID?: string) => void;
  onRetry: () => void;
}) {
  const { waiting, unreadable, channel_history_incomplete } = workspace;
  const count = waiting.length;
  const reading = workspace.designing.filter((change) => change.state === "reading");
  const heading = count > 0
    ? count === 1 ? "One thing needs you." : `${smallCounts[count] ?? count} things need you.`
    : unreadable.length === 1 ? "One change could not be read."
      : unreadable.length > 1 ? `${unreadable.length} changes could not be read.`
        : channel_history_incomplete ? "Some Project channel history is unavailable."
          : disconnected ? "Last checked, nothing needed you." : "Nothing needs you.";
  const unreadableSubject = unreadable.length === 1
    ? unreadable[0]?.summary ?? "this change"
    : "these changes";
  return (
    <WorkspaceStage layout="project" view="needs-you">
      <nav className="needs-you-nav" aria-label="Return to workspace">
        <WorkspaceLink variant="quiet" address={{ kind: "project" }} onNavigate={onNavigate}>
          ← Back to {projectName}
        </WorkspaceLink>
        {activeBuild === undefined ? null : (
          <WorkspaceLink variant="accent" address={activeBuild.address} onNavigate={onNavigate}>
            Open active build <Icon name="chevron" />
          </WorkspaceLink>
        )}
      </nav>
      <h1>{heading}</h1>
      {count === 0 && unreadable.length === 0 && !channel_history_incomplete && activeBuild === undefined && reading.length === 0 ? (
        <p className="stage-subtitle">
          {disconnected
            ? "Reconnect to check for new requests."
            : `All requests are answered. Check Project channel or return to ${projectName} to keep going.`}
        </p>
      ) : null}
      {count === 0 && unreadable.length > 0 ? (
        <p className="stage-subtitle">Nothing else needs you; {unreadableSubject} may have waiting items.</p>
      ) : null}
      {channel_history_incomplete ? (
        <p className="stage-subtitle">
          {count > 0 ? "Older Project channel messages are unavailable. " : null}
          <LinkButton onClick={() => onOpenChannel()}>Open Project channel</LinkButton>
        </p>
      ) : null}
      {count > 0 ? (
        <ul className="workspace-rows workspace-waiting">
          {waiting.map(({ request }) => {
            if (request.type === "agent") {
              const role = workspace.team.roles.find((item) => item.handle === request.value.handle);
              const name = formatSenderName(request.value.role, request.value.service_key, serviceTitles, singleServiceKey);
              const key = `agent:${request.value.kind}:${request.value.message_id ?? request.value.handle}`;
              const canRestart = request.value.kind === "error" && role !== undefined &&
                canRestartErroredRole(role) && onRestartAgent !== undefined;
              if (canRestart) {
                const restarting = restartingHandle === role.handle;
                const restartError = restartErrorHandle === role.handle ? restartErrorMessage : null;
                const detail = role.activity !== undefined && role.activity !== "" ? role.activity : stripLeadingYouMention(request.value.summary);
                return (
                  <li key={key} className="workspace-waiting-action-row">
                    <div className="workspace-waiting-copy">
                      <Badge variant="warning">{agentRequestLabels.error}</Badge>
                      <strong>{name}</strong>
                      <span className="workspace-request-detail">{detail}</span>
                      {restartError === null || restartError === undefined ? null : (
                        <p className="workspace-error workspace-waiting-error" role="alert">{restartError}</p>
                      )}
                    </div>
                    <div className="workspace-waiting-actions">
                      <Button
                        variant="primary"
                        disabled={disabled || disconnected || restartingHandle !== null}
                        onClick={() => onRestartAgent(role)}
                      >
                        {restarting ? `Restarting ${name}…` : `Restart ${name}`}
                      </Button>
                      <Button
                        variant="ghost"
                        onClick={() => onFocusAgent !== undefined ? onFocusAgent(role) : onOpenChannel()}
                      >
                        Open channel
                      </Button>
                    </div>
                  </li>
                );
              }
              return (
                <li key={key}>
                  <LinkButton onClick={() => {
                    if (request.value.kind === "message") onOpenChannel(request.value.message_id);
                    else if (request.value.kind === "error") {
                      if (role !== undefined && onFocusAgent !== undefined) onFocusAgent(role);
                      else onOpenChannel();
                    } else if (role !== undefined && role.has_terminal) onOpenAgent(role);
                    else if (role !== undefined && onFocusAgent !== undefined) onFocusAgent(role);
                    else onOpenChannel();
                  }}>
                    <Badge variant="warning">{agentRequestLabels[request.value.kind]}</Badge>
                    <strong>{name}</strong>
                    <span className="workspace-request-detail">{stripLeadingYouMention(request.value.summary)}</span>
                    <Icon name="chevron" />
                  </LinkButton>
                </li>
              );
            }
            return (
              <li key={waitingKey(request)}>
                <WorkspaceLink address={request.type === "verdict"
                  ? { kind: "verdict", id: request.value.change_id, runID: request.value.run_id }
                  : request.type === "design_update" ? {
                    kind: "change", id: request.value.change_id,
                    proposal: { revision: request.value.request_revision, design: { kind: "document", update: request.value.update_id } },
                  }
                  : {
                    kind: "change", id: request.value.change_id,
                    proposal: {
                      revision: request.value.request_revision,
                      decision: request.type === "question" ? request.value.decision_key : undefined,
                    },
                  }} onNavigate={onNavigate}>
                  <Badge variant={request.type === "design_update" ? "warning" : request.type === "question" ? "accent" : "success"}>
                    {request.type === "design_update" ? "Design update" :
                      request.type === "question" ? "Question" : request.type === "verdict" ? "Validate" : "Design"}
                  </Badge>
                  <strong>{request.value.summary}</strong>
                  <span className="workspace-request-detail">
                    {request.type === "design_update" ? "Needs your decision" : request.type === "question" ? request.value.prompt :
                      request.type === "verdict" ? "Verification passed" : "Ready to agree."}
                  </span>
                  <Icon name="chevron" />
                </WorkspaceLink>
              </li>
            );
          })}
        </ul>
      ) : null}
      <UnreadableChanges changes={unreadable} onNavigate={onNavigate} onRetry={onRetry} />
      {count === 0 && (activeBuild !== undefined || reading.length > 0) ? (
        <ul className="workspace-rows" aria-label="Work in progress">
          {activeBuild === undefined ? null : <li><WorkspaceLink address={activeBuild.address} onNavigate={onNavigate}>
            <strong>{activeBuild.title}</strong><span>{activeBuild.progress}</span>
          </WorkspaceLink></li>}
          {reading.map((change) => (
            <ProjectChangeRow key={change.change_id} change={change} state="The Architect is drafting the proposal."
              onNavigate={onNavigate} />
          ))}
        </ul>
      ) : null}
    </WorkspaceStage>
  );
}

const smallCounts = ["", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"];

const agentRequestLabels = {
  auth: "Sign-in",
  permission: "Permission",
  question: "Question",
  silent: "Not responding",
  unknown: "Input needed",
  error: "Recovery",
  message: "Message",
};

// waitingKey distinguishes separate questions and results for the same change.
function waitingKey(request: Exclude<WorkspaceAttention["request"], { type: "agent" }>) {
  if (request.type === "design_update") return request.value.change_id + "/design_update/" + request.value.update_id;
  return request.value.change_id + "/" + request.type +
    (request.type === "question" ? "/" + request.value.decision_key : "");
}

// UnreadableChanges keeps the affected changes accessible while the others stay usable.
function UnreadableChanges({ changes, onNavigate, onRetry }: {
  changes: WorkspaceOverview["unreadable"];
  onNavigate: (address: WorkspaceAddress) => void;
  onRetry: () => void;
}) {
  if (changes.length === 0) return null;
  return (
    <section className="project-band" aria-label="Unreadable changes">
      <ul className="workspace-rows">
        {changes.map((change, index) => change.change_id === undefined || change.summary === undefined
          ? <li className="workspace-unreadable" key={index}>Could not read this change right now.</li>
          : <ProjectChangeRow key={change.change_id}
              change={{ change_id: change.change_id, summary: change.summary }}
              state="Could not read this change right now." onNavigate={onNavigate} />)}
      </ul>
      <Button variant="ghost" onClick={onRetry}>Retry now</Button>
    </section>
  );
}
