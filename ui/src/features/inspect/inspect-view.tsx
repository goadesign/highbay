// Inspect reads the evaluated architecture, flows, contracts, and documents of one revision.
import React, { useState } from "react";
import { designPath, diagramChanges, highlightedPath } from "../../domain/design-path";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { Button, DesignDiagram, Icon, Ledger, LedgerRow, WorkspaceLink, WorkspaceStage, type AgreedDiagramExport } from "../../ui";
import type { StudioChange, StudioFlow, StudioSnapshot } from "../../types";
import { ContractsView } from "./contracts-view";
import { DesignDocument, type DocumentEditing } from "./design-document";

interface InspectViewProps {
  snapshot: StudioSnapshot;
  position: DesignPosition;
  subject: { title: string; changeID: string; revision: string } | undefined;
  layout?: LayoutEditor;
  onNavigate: (address: WorkspaceAddress) => void;
  onDocumentQuestion?: (file: string, passage: string) => void;
  documentEditing?: DocumentEditing;
  documentHistory?: React.ReactNode;
  historical?: boolean;
  exportAgreed?: AgreedDiagramExport;
}

interface LayoutEditor {
  draft: (viewKey: string) => string | null;
  onChange: (viewKey: string, value: string) => void;
  onSave: (viewKey: string) => void;
  saving: boolean;
  error: string | null;
}

// InspectView keeps project links and proposal links tied to their separate evaluated designs.
export function InspectView({ snapshot, position, subject, layout, onNavigate, onDocumentQuestion,
  documentEditing, documentHistory, historical, exportAgreed }: InspectViewProps) {
  const address = (design: DesignPosition): WorkspaceAddress => subject === undefined
    ? { kind: "project-design", design }
    : { kind: "change", id: subject.changeID, proposal: { revision: subject.revision, design } };
  const back: WorkspaceAddress = subject === undefined ? { kind: "project" } : {
    kind: "change", id: subject.changeID, proposal: historical ? undefined : { revision: subject.revision },
  };
  const navigation: { label: string; view: DesignPosition }[] = [
    { label: subject === undefined ? "All flows" : "Overview", view: { kind: "overview" } },
    { label: "Architecture", view: { kind: "architecture" } },
    { label: "Contracts", view: { kind: "contracts" } },
    { label: "Design doc", view: { kind: "document" } },
  ];
  if (snapshot.compared_with !== "none") navigation.push({ label: "Before & after", view: { kind: "changes" } });
  const selectedFlow = position.kind === "overview" ? snapshot.flows.find((flow) => flow.key === position.flowKey) : undefined;
  const path = selectedFlow === undefined ? undefined : designPath(selectedFlow, snapshot.trace_ticks);
  return <WorkspaceStage layout="inspect" view="inspect" section={position.kind}>
    <header className="inspect-header">
      <WorkspaceLink variant="quiet" address={back} onNavigate={onNavigate}>
        {subject === undefined ? "‹ Project" : historical ? "‹ Current proposal" : "‹ The proposal"}
      </WorkspaceLink>
      <div className="inspect-heading">
        <h1>{subject?.title ?? "The system as merged"}</h1>
        {position.kind === "document" ? documentHistory : null}
      </div>
      <nav className="overview-tabs" aria-label="Evaluated design">
        {navigation.map(({ label, view }) => <WorkspaceLink key={view.kind} address={address(view)}
          onNavigate={onNavigate} current={view.kind === position.kind}>{label}</WorkspaceLink>)}
      </nav>
    </header>
    {snapshot.stale ? <p className="inspect-status" role="status">The latest draft could not be evaluated. Showing the last evaluated design.</p> : null}
    {snapshot.refresh_state === "running" && !snapshot.stale ? <p className="inspect-status" role="status">Evaluating the design…</p> : null}
    {snapshot.refresh_state === "failed" && !snapshot.stale ? <p className="inspect-status" role="status">This design could not be evaluated.</p> : null}
    {snapshot.diagnostics.length === 0 || position.kind !== "overview" ? null : (
      <div className="inspect-status surface-card">
        <h2>Design checks</h2>
        <ul>{snapshot.diagnostics.map((item, index) => <li key={index}>{item.message}</li>)}</ul>
      </div>
    )}
    {position.kind === "contracts" ? <ContractsView snapshot={snapshot} address={address} position={position} onNavigate={onNavigate} /> : null}
    {position.kind === "document" ? <DesignDocument snapshot={snapshot} address={address} position={position}
      onNavigate={onNavigate} onAsk={onDocumentQuestion} editing={documentEditing} /> : null}
    {position.kind === "changes" ? <DesignChanges changes={snapshot.changes} base={snapshot.compared_with === "confirmed_revision"
      ? "The agreed design" : snapshot.base_commit === undefined ? "" : `Project commit ${snapshot.base_commit.slice(0, 8)}`} /> : null}
    {position.kind === "overview" ? (
      <div className="inspect-reading" data-flows={true}>
        <section className="inspect-list" aria-label="Flows">
          <div className="walk-section-head">
            <h2>Flows <small>{snapshot.flows.length}</small></h2>
          </div>
          {snapshot.flows.length === 0 ? <p>The evaluation contains no flows.</p> : (
            <div className="overview-lanes" aria-label="Flows">
              {(selectedFlow === undefined ? snapshot.flows : [selectedFlow]).map((flow) => <FlowLane key={flow.key}
                flow={flow} snapshot={snapshot} subject={subject} address={address} onNavigate={onNavigate} />)}
            </div>
          )}
          <div className="workspace-actions">
            {selectedFlow === undefined ? null : <WorkspaceLink address={address({ kind: "overview" })} onNavigate={onNavigate}>All flows</WorkspaceLink>}
            {selectedFlow === undefined || subject === undefined ? null : (
              <WorkspaceLink variant="accent" address={{ kind: "change", id: subject.changeID, proposal: { revision: subject.revision,
                walk: { kind: "flow", flowKey: selectedFlow.key } } }} onNavigate={onNavigate}>Open numbered trace <Icon name="arrow" /></WorkspaceLink>
            )}
          </div>
        </section>
        <section className="inspect-record" aria-label="Architecture">
          <div className="overview-pane">
            <div className="overview-pane-head">
              <h2>{selectedFlow === undefined ? "Architecture" : selectedFlow.title}</h2>
              <WorkspaceLink variant="quiet" address={address({ kind: "architecture" })} onNavigate={onNavigate}>Open architecture <Icon name="arrow" /></WorkspaceLink>
            </div>
            {selectedFlow?.description === undefined ? null : <p className="overview-status">{selectedFlow.description}</p>}
            <InspectArchitecture snapshot={snapshot} position={{ kind: "architecture", viewKey: selectedFlow === undefined ? undefined : snapshot.services_views[0]?.view_key }}
              address={address} onNavigate={onNavigate} exportAgreed={exportAgreed}
              highlighted={selectedFlow === undefined || path === undefined ? undefined : highlightedPath(selectedFlow, path.ticks)} />
          </div>
        </section>
      </div>
    ) : null}
    {position.kind === "architecture" ? <div className="inspect-record">
      <InspectArchitecture key={position.viewKey ?? "default"} snapshot={snapshot} position={position} address={address}
        layout={layout} onNavigate={onNavigate} exportAgreed={exportAgreed} />
    </div> : null}
  </WorkspaceStage>;
}

// FlowLane renders DDD's horizontal flow step-cards (◇ trigger → steps → ● outcome) with owning service tags.
function FlowLane({ flow, snapshot, subject, address, onNavigate }: {
  flow: StudioFlow;
  snapshot: StudioSnapshot;
  subject: InspectViewProps["subject"];
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const answered = new Set(snapshot.decision_answers.filter((answer) => answer.status === "confirmed" || answer.status === "draft")
    .map((answer) => answer.decision_key));
  const questions = snapshot.decisions.filter((decision) => decision.flow_key === flow.key && !answered.has(decision.key));
  return (
    <article className="overview-lane">
      <div className="overview-lane-head">
        <h3><WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>{flow.title}</WorkspaceLink></h3>
        {flow.branches.length === 0 ? null : <small>{flow.branches.length} {flow.branches.length === 1 ? "branch" : "branches"}</small>}
      </div>
      <ol className="inspect-flow-steps">
        {flow.steps.map((step, index) => {
          const area = snapshot.areas.find((item) => item.key === step.area_key);
          const service = area?.container_key === undefined ? undefined : snapshot.service_contracts.find((item) => item.container_key === area.container_key);
          const stepQuestions = questions.filter((item) => item.step_key === step.key);
          const unique = snapshot.flows.filter((item) => item.steps.some((entry) => entry.key === step.key)).length === 1;
          const issues = snapshot.skeptic_findings.filter((item) => item.kind === "defect" && !item.stale_target &&
            item.rechecks.at(-1)?.outcome !== "passed" && (item.target_key === `${flow.key}/${step.key}` ||
            item.target_key === `${flow.key}.${step.key}` || (unique && item.target_key === step.key)));
          const isStart = index === 0 || step.kind === "trigger";
          const isEnd = step.is_outcome || index === flow.steps.length - 1;
          return (
            <li key={step.key} className="overview-step-item">
              <div className="overview-step"
                data-start={isStart || undefined}
                data-end={isEnd || undefined}
                data-assumed={step.assumptions.length > 0 || undefined}
                data-ask={stepQuestions.length > 0 || undefined}>
                <strong>{step.summary || step.key}</strong>
                <div className="overview-step-meta">
                  {service === undefined ? null : (
                    <span className="overview-tag">
                      <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })}
                        onNavigate={onNavigate}>{service.title}</WorkspaceLink>
                    </span>
                  )}
                  {step.branch_label === undefined ? null : <span className="overview-issue">{step.branch_label}</span>}
                  {step.assumptions.length === 0 ? null : <span className="overview-issue" title={step.assumptions.join(" · ")}>Assumed</span>}
                  {stepQuestions.map((question) => subject === undefined ? <span key={question.key} className="overview-issue">{question.prompt}</span> : (
                    <WorkspaceLink key={question.key} address={{ kind: "change", id: subject.changeID, proposal: { revision: subject.revision, decision: question.key } }}
                      onNavigate={onNavigate}>{question.prompt}</WorkspaceLink>
                  ))}
                  {issues.map((issue) => <span key={issue.id} className="overview-issue">{issue.title}</span>)}
                </div>
              </div>
            </li>
          );
        })}
      </ol>
    </article>
  );
}

// InspectArchitecture fits an authored view and lets the reader inspect the selected record.
function InspectArchitecture({ snapshot, position, address, onNavigate, highlighted, layout, exportAgreed }: {
  snapshot: StudioSnapshot;
  position: Extract<DesignPosition, { kind: "architecture" }>;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  highlighted?: ReadonlySet<string>;
  layout?: LayoutEditor;
  exportAgreed?: AgreedDiagramExport;
}) {
  const [editing, setEditing] = useState(false);
  const views = [
    ...(snapshot.proposal_view_key === undefined ? [] : [{ view_key: snapshot.proposal_view_key, title: "Proposal scope", scope: "Proposal scope" }]),
    ...snapshot.services_views.map((view, index) => ({
      ...view, title: view.title ?? "Services", scope: index === 0 ? "Whole system" : view.title ?? view.view_key,
    })),
    ...snapshot.system_context_views.map((view) => ({ ...view, title: view.title ?? "System context", scope: "System context" })),
    ...snapshot.flows.flatMap((flow) => flow.diagram_view_key === undefined ? [] :
      [{ view_key: flow.diagram_view_key, title: flow.title, scope: flow.title }]),
  ];
  const view = position.viewKey === undefined ? views[0] : views.find((item) => item.view_key === position.viewKey);
  const key = position.selection;
  const draft = view === undefined ? null : layout?.draft(view.view_key) ?? null;
  const authored = view !== undefined && snapshot.subject_kind === "repository_head" &&
    [...snapshot.services_views, ...snapshot.system_context_views].some((entry) => entry.view_key === view.view_key);
  const editor = authored ? layout : undefined;
  return <>
    {views.length < 2 ? null : <nav className="walk-paths" aria-label="Architecture views">
      {views.map((entry) => <WorkspaceLink key={entry.view_key} address={address({ kind: "architecture", viewKey: entry.view_key })}
        current={entry.view_key === view?.view_key} onNavigate={onNavigate}>
        {entry.title}
      </WorkspaceLink>)}
    </nav>}
    {view === undefined || editor === undefined ? null : <div className="workspace-actions">
      <Button variant="secondary" disabled={editor.saving} aria-pressed={editing} onClick={() => setEditing(!editing)}>
        {editing ? "Finish arranging" : "Arrange layout"}
      </Button>
      {draft === null && !snapshot.baseline_layout_dirty ? null : (
        <Button variant="primary" disabled={editor.saving} onClick={() => editor.onSave(view.view_key)}>
          {editor.saving ? "Saving…" : "Save layout"}
        </Button>
      )}
      {editor.error === null ? null : <p role="alert">{editor.error}</p>}
    </div>}
    {view === undefined ? <>
      <p>{position.viewKey === undefined ? "Architecture is available after the design includes an evaluated diagram." : "This diagram is unavailable in the selected design."}</p>
      {snapshot.service_contracts.length === 0 ? null : <Ledger label="Services">{snapshot.service_contracts.map((item) => <LedgerRow key={item.service_key}>
        <WorkspaceLink address={address({ kind: "contracts", serviceKey: item.service_key })} onNavigate={onNavigate}>{item.title}</WorkspaceLink>
      </LedgerRow>)}</Ledger>}
    </> : <DesignDiagram scope={view.scope} snapshot={snapshot} viewKey={view.view_key} address={address} onNavigate={onNavigate}
      exportAgreed={exportAgreed}
      arrangement={{ saved: layoutToDraw(snapshot.layout_json, view.view_key, draft), editing,
        onChange: editing && !editor?.saving ? editor?.onChange : undefined }}
      diffMarks={diagramChanges(snapshot)} highlightedKeys={highlighted} dimUnhighlighted={highlighted !== undefined}
      selection={{ key, onChange: (selection) => onNavigate(address({ kind: "architecture", viewKey: view.view_key, selection })) }} />}
  </>;
}

// layoutToDraw overlays an unfinished arrangement on the server's saved views.
function layoutToDraw(saved: string, viewKey: string, draft: string | null): string {
  if (draft === null) return saved === "" ? "{}" : saved;
  const layouts: unknown = JSON.parse(saved === "" ? "{}" : saved);
  const current: unknown = JSON.parse(draft);
  return JSON.stringify({ ...(isRecord(layouts) ? layouts : {}), [viewKey]: current });
}

// DesignChanges reads the bounded excerpts and comparison base supplied by Highbay.
function DesignChanges({ changes, base }: { changes: StudioChange[]; base: string }) {
  return <section className="inspect-record">
    <h2>Before &amp; after</h2>
    {base === "" ? null : <p className="overview-status">Compared with {base}</p>}
    <Ledger label="Design changes">{changes.map((change) => <LedgerRow key={JSON.stringify([change.kind, change.parent_key, change.key])}>
      <strong>{change.title}</strong> · {change.change}
      <div className="inspect-comparison">
        {change.before === undefined ? null : <div><h3>Before</h3><p>{change.before}</p></div>}
        {change.after === undefined ? null : <div><h3>After</h3><p>{change.after}</p></div>}
      </div>
    </LedgerRow>)}</Ledger>
  </section>;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
