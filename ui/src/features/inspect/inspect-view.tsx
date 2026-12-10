// Inspect reads the evaluated architecture, flows, contracts, and documents of one revision.
import React, { useEffect, useRef, useState } from "react";
import { designChangePosition, designPath, diagramChanges, highlightedPath } from "../../domain/design-path";
import { findContainingViewKey } from "../../domain/decision-deltas";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import {
  Badge, Button, DesignDiagram, DesignStudioHeader, FlowStepLane, Icon, Ledger, LedgerRow, Select, SplitPane, WorkspaceLink, WorkspaceStage,
  renderMessageMarkdown, type AgreedDiagramExport,
} from "../../ui";
import type { Transport } from "../../transport";
import type { StudioChange, StudioSnapshot } from "../../types";
import { ContractsView } from "./contracts-view";
import { DesignDocument, type DocumentEditing } from "./design-document";

import { SourceView } from "./source-view";

interface InspectViewProps {
  snapshot: StudioSnapshot;
  request: Transport;
  onRefresh: () => void;
  position: DesignPosition;
  subject: { title: string; changeID: string; revision: string; saved?: true; latestRevision?: string } | undefined;
  layout?: LayoutEditor;
  onNavigate: (address: WorkspaceAddress) => void;
  onQuestion?: (position: Extract<DesignPosition, { kind: "document" | "contracts" }>, subject: string) => void;
  documentEditing?: DocumentEditing;
  documentHistory?: React.ReactNode;
  notice?: React.ReactNode;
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

const changeLabels: Record<StudioChange["change"], { label: string; variant: "success" | "accent" | "destructive" }> = {
  added: { label: "Added", variant: "success" },
  changed: { label: "Changed", variant: "accent" },
  removed: { label: "Removed", variant: "destructive" },
};

// InspectView keeps project links and proposal links tied to their separate evaluated designs.
export function InspectView({ snapshot, request, onRefresh, position, subject, layout, onNavigate, onQuestion,
  documentEditing, documentHistory, notice, historical, exportAgreed }: InspectViewProps) {
  const saved = historical ? true : subject?.saved;
  const address = (design: DesignPosition): WorkspaceAddress => subject === undefined
    ? { kind: "project-design", design }
    : { kind: "change", id: subject.changeID, proposal: { revision: subject.revision, saved, design } };
  const back: WorkspaceAddress = subject === undefined ? { kind: "project" } :
    historical && subject.latestRevision !== undefined ? {
      kind: "change", id: subject.changeID, proposal: { revision: subject.latestRevision, design: position },
    } : { kind: "change", id: subject.changeID, proposal: saved ? undefined : { revision: subject.revision } };
  const navigation: { label: string; view: DesignPosition }[] = [
    { label: subject === undefined ? "All flows" : "Overview", view: { kind: "overview" } },
    { label: "Architecture", view: { kind: "architecture" } },
    { label: "Contracts", view: { kind: "contracts" } },
    { label: "Goa source", view: { kind: "source" } },
    { label: "Design doc", view: { kind: "document" } },
  ];
  if (snapshot.compared_with !== "none") navigation.push({ label: "Before and after", view: { kind: "changes" } });
  const overviewAddress: WorkspaceAddress = subject === undefined
    ? { kind: "project-design", design: { kind: "overview" } }
    : { kind: "change", id: subject.changeID, proposal: saved ? { revision: subject.revision, saved } : { revision: subject.revision } };
  const selectedFlow = position.kind === "overview" ? snapshot.flows.find((flow) => flow.key === position.flowKey) : undefined;
  const path = selectedFlow === undefined ? undefined : designPath(selectedFlow, snapshot.trace_ticks);
  const overviewViewKey = selectedFlow === undefined ? snapshot.proposal_view_key ?? snapshot.services_views[0]?.view_key : snapshot.services_views[0]?.view_key;
  return (
    <WorkspaceStage layout="inspect" view="inspect" section={position.kind}>
      {subject === undefined ? (
        <header className="inspect-header">
          <WorkspaceLink variant="quiet" address={back} onNavigate={onNavigate}>‹ Project</WorkspaceLink>
          <div className="inspect-heading">
            <h1>The system as merged</h1>
            {position.kind === "document" && documentHistory !== undefined ? (
              <div className="doc-updates-slot">{documentHistory}</div>
            ) : null}
          </div>
          <nav className="overview-tabs" aria-label="Evaluated design">
            {navigation.map(({ label, view }) => (
              <WorkspaceLink key={view.kind} address={address(view)} onNavigate={onNavigate} current={view.kind === position.kind}>
                {label}
              </WorkspaceLink>
            ))}
          </nav>
        </header>
      ) : (
        <DesignStudioHeader
          title={subject.title}
          activeTab={position.kind}
          comparedWith={snapshot.compared_with}
          overviewAddress={overviewAddress}
          designAddress={address}
          onNavigate={onNavigate}
          eyebrow={historical ? (
            <WorkspaceLink variant="quiet" address={back} title={subject.title} onNavigate={onNavigate}>
              Earlier version · Go to latest
            </WorkspaceLink>
          ) : saved ? (
            <WorkspaceLink variant="quiet" address={back} title={subject.title} onNavigate={onNavigate}>
              Agreed version · Go to latest
            </WorkspaceLink>
          ) : undefined}
          actions={position.kind === "document" && documentHistory !== undefined ? (
            <div className="doc-updates-slot">{documentHistory}</div>
          ) : undefined}
        />
      )}
      {notice}
      {snapshot.stale ? <p className="inspect-status" role="status">The latest draft could not be evaluated. Showing the last evaluated design.</p> : null}
      {snapshot.refresh_state === "running" && !snapshot.stale ? <p className="inspect-status" role="status">Evaluating the design…</p> : null}
      {snapshot.refresh_state === "failed" && !snapshot.stale ? <p className="inspect-status" role="status">This design could not be evaluated.</p> : null}
      {snapshot.diagnostics.length === 0 || position.kind !== "overview" ? null : (
        <div className="inspect-status surface-card">
          <h2>Design checks</h2>
          <ul>{snapshot.diagnostics.map((item, index) => <li key={index}>{item.message}</li>)}</ul>
        </div>
      )}
      {position.kind === "contracts" ? <ContractsView snapshot={snapshot} address={address} position={position} onNavigate={onNavigate}
        onAsk={onQuestion} /> : null}
      {position.kind === "source" ? <SourceView snapshot={snapshot} position={position} address={address}
        request={request} onRefresh={onRefresh} onNavigate={onNavigate} /> : null}
      {position.kind === "document" ? <DesignDocument snapshot={snapshot} address={address} position={position}
        flowAddress={subject === undefined || saved ? undefined :
          (walk) => ({ kind: "change", id: subject.changeID, proposal: { revision: subject.revision, walk } })}
        onNavigate={onNavigate} onAsk={onQuestion === undefined ? undefined :
          (file, passage) => onQuestion({ kind: "document", file }, passage)} editing={documentEditing} /> : null}
      {position.kind === "changes" ? (
        <DesignChanges
          changes={snapshot.changes}
          base={snapshot.compared_with === "confirmed_revision"
            ? "the agreed design"
            : snapshot.base_commit === undefined ? "" : `the checked-out commit (${snapshot.base_commit.slice(0, 7)})`}
          address={address}
          onNavigate={onNavigate}
        />
      ) : null}
      {position.kind === "overview" ? (
        <div className="inspect-reading" data-flows={true}>
          <SplitPane
            storageKey="highbay:inspect-overview-split"
            layout="content"
            defaultRatio={0.58}
            minRatio={0.34}
            maxRatio={0.74}
            label="Resize flows and architecture panes"
            primary={
              <section className="inspect-list" aria-label="Flows">
            <div className="walk-section-head">
              <h2>Flows <small>{snapshot.flows.length}</small></h2>
            </div>
            {snapshot.flows.length === 0 ? <p>The evaluation contains no flows.</p> : (
              <div className="overview-lanes" aria-label="Flows">
                {(selectedFlow === undefined ? snapshot.flows : [selectedFlow]).map((flow) => (
                  <FlowStepLane
                    key={flow.key}
                    flow={flow}
                    snapshot={snapshot}
                    heading={
                      <WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>
                        {flow.title}
                      </WorkspaceLink>
                    }
                    contractAddress={(serviceKey) => address({ kind: "contracts", serviceKey })}
                    questionAddress={subject === undefined || saved ? undefined : (decisionKey) => ({
                      kind: "change",
                      id: subject.changeID,
                      proposal: { revision: subject.revision, decision: decisionKey },
                    })}
                    onNavigate={onNavigate}
                  />
                ))}
              </div>
            )}
            <div className="workspace-actions">
              {selectedFlow === undefined ? null : <WorkspaceLink address={address({ kind: "overview" })} onNavigate={onNavigate}>All flows</WorkspaceLink>}
              {selectedFlow === undefined || subject === undefined ? null : (
                <WorkspaceLink variant="accent" address={{
                  kind: "change", id: subject.changeID, proposal: {
                    revision: subject.revision,
                    saved,
                    walk: { kind: "flow", flowKey: selectedFlow.key },
                  },
                }} onNavigate={onNavigate}>Open numbered trace <Icon name="arrow" /></WorkspaceLink>
              )}
            </div>
              </section>
            }
            secondary={
              <section className="inspect-record" aria-label="Architecture">
            <div className="overview-pane">
              <div className="overview-pane-head">
                <h2>{selectedFlow === undefined ? "Architecture" : selectedFlow.title}</h2>
                <WorkspaceLink variant="quiet" address={address({ kind: "architecture", viewKey: overviewViewKey })} onNavigate={onNavigate}>
                  Inspect in Architecture <Icon name="arrow" />
                </WorkspaceLink>
              </div>
              {selectedFlow?.description === undefined ? null : <p className="overview-status">{selectedFlow.description}</p>}
              <InspectArchitecture
                snapshot={snapshot}
                position={{ kind: "architecture", viewKey: overviewViewKey }}
                address={address}
                onNavigate={onNavigate}
                exportAgreed={exportAgreed}
                embedded
                highlighted={selectedFlow === undefined || path === undefined ? undefined : highlightedPath(selectedFlow, path.ticks)}
              />
            </div>
              </section>
            }
          />
        </div>
      ) : null}
      {position.kind === "architecture" ? (
        <div className="inspect-record">
          <InspectArchitecture snapshot={snapshot} position={position} address={address}
            layout={layout} onNavigate={onNavigate} exportAgreed={exportAgreed} />
        </div>
      ) : null}
    </WorkspaceStage>
  );
}

// InspectArchitecture fits an authored view and provides DDD's single-row View / Find / Arrange toolbar.
function InspectArchitecture({ snapshot, position, address, onNavigate, highlighted, layout, exportAgreed, embedded = false }: {
  snapshot: StudioSnapshot;
  position: Extract<DesignPosition, { kind: "architecture" }>;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  highlighted?: ReadonlySet<string>;
  layout?: LayoutEditor;
  exportAgreed?: AgreedDiagramExport;
  embedded?: boolean;
}) {
  const [editing, setEditing] = useState(false);
  const [focusSelectionToken, setFocusSelectionToken] = useState(0);
  const findServiceRef = useRef<HTMLButtonElement | null>(null);
  const suppressFindCloseFocusRef = useRef(false);
  const returnFocusToFindRef = useRef(false);

  useEffect(() => {
    setEditing(false);
  }, [position.viewKey]);
  const primaryViews = [
    ...(snapshot.proposal_view_key === undefined ? [] : [{ view_key: snapshot.proposal_view_key, title: "Design scope", scope: "Design scope" }]),
    ...snapshot.services_views.map((view, index) => ({
      ...view, title: view.title ?? "Services", scope: index === 0 ? "Whole system" : view.title ?? view.view_key,
    })),
    ...snapshot.system_context_views.map((view) => ({ ...view, title: view.title ?? "System context", scope: "System context" })),
  ];
  const flowViews = embedded ? [] : snapshot.flows.flatMap((flow) => flow.diagram_view_key === undefined ? [] :
    [{ view_key: flow.diagram_view_key, title: flow.title, scope: flow.title }]);
  // An exact link from a document can open a branch without filling the
  // Architecture picker with branches the reader did not select.
  const branchView = !embedded && position.viewKey !== undefined ? snapshot.flows.flatMap((flow) =>
    flow.branches.filter((branch) => branch.diagram_view_key === position.viewKey).map((branch) => ({
      view_key: branch.diagram_view_key, title: flow.title + " · " + branch.label, scope: branch.label,
    })),
  )[0] : undefined;
  const views = [...primaryViews, ...flowViews, ...(branchView?.view_key === undefined ? [] :
    [{ ...branchView, view_key: branchView.view_key }])];
  const view = position.viewKey === undefined ? views[0] : views.find((item) => item.view_key === position.viewKey);
  const key = position.selection;
  const draft = view === undefined ? null : layout?.draft(view.view_key) ?? null;
  const authored = view !== undefined && snapshot.subject_kind === "repository_head" &&
    [...snapshot.services_views, ...snapshot.system_context_views].some((entry) => entry.view_key === view.view_key);
  const editor = authored ? layout : undefined;
  const selectableServices = snapshot.service_contracts.filter((item) => item.container_key !== undefined);

  return (
    <>
      {embedded || (views.length < 2 && editor === undefined && selectableServices.length < 2) ? null : (
        <div className="arch-toolbar">
          {views.length < 2 ? null : (
            <label className="arch-control">
              <span>View</span>
              <Select
                size="sm"
                aria-label="Architecture view"
                value={view?.view_key ?? ""}
                options={views.map((entry) => ({ value: entry.view_key, label: entry.title }))}
                onValueChange={(nextKey) => {
                  if (nextKey !== "") {
                    returnFocusToFindRef.current = false;
                    setFocusSelectionToken(0);
                    onNavigate(address({ kind: "architecture", viewKey: nextKey }));
                  }
                }}
              />
            </label>
          )}
          {selectableServices.length < 2 || view === undefined ? null : (
            <label className="arch-control">
              <span>Find a service</span>
              <Select
                triggerRef={findServiceRef}
                size="sm"
                aria-label="Find a service"
                value={selectableServices.some((item) => item.container_key === key) ? key ?? "" : ""}
                options={[
                  { value: "", label: "Jump to service…" },
                  ...selectableServices.map((item) => ({ value: item.container_key ?? item.service_key, label: item.title })),
                ]}
                onCloseAutoFocus={(event) => {
                  if (suppressFindCloseFocusRef.current) {
                    suppressFindCloseFocusRef.current = false;
                    event.preventDefault();
                  }
                }}
                onValueChange={(nextSelection) => {
                  if (nextSelection !== "") {
                    suppressFindCloseFocusRef.current = true;
                    returnFocusToFindRef.current = true;
                    setFocusSelectionToken((count) => count + 1);
                  } else {
                    returnFocusToFindRef.current = false;
                  }
                  const targetView = nextSelection === ""
                    ? view.view_key
                    : findContainingViewKey(snapshot.model_json, view.view_key, views.map((entry) => entry.view_key), nextSelection);
                  onNavigate(address({ kind: "architecture", viewKey: targetView, selection: nextSelection || undefined }));
                }}
              />
            </label>
          )}
          {view === undefined || editor === undefined ? null : (
            <div className="workspace-actions">
              <Button variant="secondary" disabled={editor.saving} aria-pressed={editing} onClick={() => setEditing(!editing)}>
                {editing ? "Finish arranging" : "Arrange layout"}
              </Button>
              {draft === null && !snapshot.baseline_layout_dirty ? null : (
                <Button variant="primary" disabled={editor.saving} onClick={() => editor.onSave(view.view_key)}>
                  {editor.saving ? "Saving…" : "Save layout"}
                </Button>
              )}
              {editor.error === null ? null : <p role="alert">{editor.error}</p>}
            </div>
          )}
        </div>
      )}
      {view === undefined ? (
        <>
          <p>{position.viewKey === undefined ? "Architecture is available after the design includes an evaluated diagram." : "This diagram is unavailable in the selected design."}</p>
          {snapshot.service_contracts.length === 0 ? null : (
            <Ledger label="Services">
              {snapshot.service_contracts.map((item) => (
                <LedgerRow key={item.service_key}>
                  <WorkspaceLink address={address({ kind: "contracts", serviceKey: item.service_key })} onNavigate={onNavigate}>{item.title}</WorkspaceLink>
                </LedgerRow>
              ))}
            </Ledger>
          )}
        </>
      ) : (
        <DesignDiagram
          scope={view.scope}
          snapshot={snapshot}
          viewKey={view.view_key}
          presentation={branchView?.view_key === view.view_key ? "sequence" : undefined}
          embedded={embedded}
          showSource={!embedded && Object.keys(snapshot.design_docs.source_files).some((file) => file.endsWith(".go"))}
          address={address}
          onNavigate={onNavigate}
          exportAgreed={exportAgreed}
          arrangement={{
            saved: layoutToDraw(snapshot.layout_json, view.view_key, draft),
            editing,
            onChange: editing && !editor?.saving ? editor?.onChange : undefined,
          }}
          diffMarks={diagramChanges(snapshot)}
          highlightedKeys={highlighted}
          dimUnhighlighted={highlighted !== undefined}
          selection={{
            key,
            onChange: (selection) => {
              if (selection !== undefined) returnFocusToFindRef.current = false;
              onNavigate(address({ kind: "architecture", viewKey: view.view_key, selection }));
            },
          }}
          focusSelection={{
            token: focusSelectionToken,
            onReturnFocus: () => {
              if (!returnFocusToFindRef.current) return false;
              returnFocusToFindRef.current = false;
              window.requestAnimationFrame(() => findServiceRef.current?.focus({ preventScroll: true }));
              return true;
            },
          }}
        />
      )}
    </>
  );
}

// layoutToDraw overlays an unfinished arrangement on the server's saved views.
function layoutToDraw(saved: string, viewKey: string, draft: string | null): string {
  if (draft === null) return saved === "" ? "{}" : saved;
  const layouts: unknown = JSON.parse(saved === "" ? "{}" : saved);
  const current: unknown = JSON.parse(draft);
  return JSON.stringify({ ...(isRecord(layouts) ? layouts : {}), [viewKey]: current });
}

// DesignChanges renders DDD's centered Before-and-after diff cards (inspect--before-after.html).
function DesignChanges({ changes, base, address, onNavigate }: {
  changes: StudioChange[];
  base: string;
  address: (design: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <section className="record-column" aria-label="Before and after">
      {base === "" ? null : <p className="overview-status">Compared with {base}.</p>}
      {changes.length === 0 ? <p className="overview-status">No structural or document changes recorded.</p> : (
        <div className="change-cards">
          {changes.map((change) => {
            const meta = changeLabels[change.change];
            const target = designChangePosition(change);
            return (
              <article className="change-card" key={JSON.stringify([change.kind, change.parent_key, change.key])}>
                <div className="change-card-head">
                  <Badge variant={meta.variant}>{meta.label}</Badge>
                  <h3>
                    <WorkspaceLink address={address(target)} onNavigate={onNavigate}>{change.title}</WorkspaceLink>
                  </h3>
                </div>
                {change.before !== undefined && change.after !== undefined ? (
                  <dl className="change-diff">
                    <div><dt>Before</dt><dd>{renderMessageMarkdown(change.before, { softBreak: "space" })}</dd></div>
                    <div><dt>After</dt><dd>{renderMessageMarkdown(change.after, { softBreak: "space" })}</dd></div>
                  </dl>
                ) : change.after !== undefined ? (
                  <div className="change-card-body">{renderMessageMarkdown(change.after, { softBreak: "space" })}</div>
                ) : change.before !== undefined ? (
                  <div className="change-card-body">{renderMessageMarkdown(change.before, { softBreak: "space" })}</div>
                ) : null}
              </article>
            );
          })}
        </div>
      )}
    </section>
  );
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
