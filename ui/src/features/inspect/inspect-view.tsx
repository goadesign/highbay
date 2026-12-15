// Inspect reads the evaluated architecture, flows, contracts, and documents of one revision.
import React, { useEffect, useRef, useState } from "react";
import { architectureViews, compileFailureRow, designUpdateNeeded, designChangePosition, designCheckFactRows, designCheckLeadLine, designCheckPersonText, designChecked, designPath, diagramChanges, firstContentDesignPosition, generationUpgradeDiagnostic, hasDesignComparison, highlightedPath, tabHasContent } from "../../domain/design-path";
import { findContainingViewKey } from "../../domain/decision-deltas";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import {
  Badge, Button, DesignDiagram, DesignStudioHeader, Ledger, LedgerRow, Select, WorkspaceLink, WorkspaceStage,
  renderMessageMarkdown, type AgreedDiagramExport,
} from "../../ui";
import type { Transport } from "../../transport";
import type { EmbeddedDesignChanges, StudioChange, StudioDesignDiagnostic, StudioSnapshot } from "../../types";
import { ContractsView } from "./contracts-view";
import { DesignDocument, type DocumentEditing } from "./design-document";
import { FlowsView } from "./flows-view";
import { SourceView } from "./source-view";

interface InspectViewProps {
  snapshot: StudioSnapshot;
  request: Transport;
  onRefresh: () => void;
  // position is undefined only for the Current design landing, which opens
  // its first tab with content.
  position: DesignPosition | undefined;
  subject: { title: string; changeID: string; revision: string; saved?: true; latestRevision?: string } | undefined;
  openDecisionKeys?: ReadonlySet<string>;
  layout?: LayoutEditor;
  onNavigate: (address: WorkspaceAddress) => void;
  // onResolveLanding replaces the address when the Current design landing
  // resolves to its first tab with content; only the project host passes it.
  onResolveLanding?: (address: WorkspaceAddress) => void;
  onQuestion?: (position: Extract<DesignPosition, { kind: "document" | "contracts" }>, subject: string) => void;
  documentEditing?: DocumentEditing;
  documentHistory?: React.ReactNode;
  notice?: React.ReactNode;
  // designNotices is the design-level notice area above the tabs: typed
  // whole-design cards the host supplies (for example, a project
  // update card). It renders on every tab, Goa source and Design doc
  // included. When designUpdateNeeded(snapshot) holds, the host has
  // supplied the card that explains the failed check, and InspectView
  // suppresses its generic could-not-be-evaluated texts.
  designNotices?: React.ReactNode;
  historical?: boolean;
  exportAgreed?: AgreedDiagramExport;
  reviewOpen?: boolean;
}

interface LayoutEditor {
  draft: (viewKey: string) => string | null;
  onChange: (viewKey: string, value: string) => void;
  onSave: (viewKey: string) => void;
  saving: boolean;
  error: string | null;
}

// checkRow renders one Design checks fact row with its source context
// when the row describes a single diagnostic. The diagnostic's own
// message is the Architect's text and never prints.
function checkRow(row: { fact: string; source: string | null }) {
  return <>{row.fact}{row.source === null ? null : ` (${row.source})`}</>;
}

const changeLabels: Record<StudioChange["change"], { label: string; variant: "success" | "accent" | "destructive" }> = {
  added: { label: "Added", variant: "success" },
  changed: { label: "Changed", variant: "accent" },
  removed: { label: "Removed", variant: "destructive" },
};

// InspectView keeps project links and proposal links tied to their separate evaluated designs.
export function InspectView({ snapshot, request, onRefresh, position, subject, openDecisionKeys, layout, onNavigate, onQuestion,
  documentEditing, documentHistory, notice, designNotices, historical, exportAgreed, onResolveLanding, reviewOpen }: InspectViewProps) {
  const saved = historical ? true : subject?.saved;
  // resolved is the tab the reader sees: the addressed tab, or for the
  // landing the first tab with content in tab order.
  const resolved = position ?? firstContentDesignPosition(snapshot);
  const address = (design: DesignPosition): WorkspaceAddress => subject === undefined
    ? { kind: "project-design", design }
    : { kind: "change", id: subject.changeID, proposal: { revision: subject.revision, saved, design } };
  // Resolve a landing address once, when it arrives, by replacing the
  // address with the chosen tab: snapshot updates after arrival must never
  // move the reader to another tab, a reload keeps the chosen tab, and Back
  // does not step through a landing entry. The boolean dependencies refire
  // when a landing address arrives on an already-mounted view (for example,
  // clicking the Current design header link while already reading the
  // design) and stay quiet across snapshot updates that keep the same
  // address kind. This view mounts only with a loaded design, so the
  // snapshot at arrival is the deciding one.
  useEffect(() => {
    if (position === undefined && subject === undefined) {
      onResolveLanding?.(address(firstContentDesignPosition(snapshot)));
    }
  }, [position === undefined, subject === undefined]);
  const back: WorkspaceAddress = subject === undefined ? { kind: "project" } :
    historical && subject.latestRevision !== undefined ? {
      kind: "change", id: subject.changeID, proposal: { revision: subject.latestRevision, design: resolved },
    } : { kind: "change", id: subject.changeID, proposal: saved ? undefined : { revision: subject.revision } };
  const navigation: { label: string; view: DesignPosition }[] = [
    { label: subject === undefined ? "All flows" : "Overview", view: { kind: "overview" } },
    { label: "Architecture", view: { kind: "architecture" } },
    { label: "Contracts", view: { kind: "contracts" } },
    { label: "Goa source", view: { kind: "source" } },
    { label: "Design doc", view: { kind: "document" } },
  ];
  if (hasDesignComparison(snapshot)) {
    navigation.push({ label: "Before and after", view: { kind: "changes" } });
  }
  const overviewAddress: WorkspaceAddress = subject === undefined
    ? { kind: "project-design", design: { kind: "overview" } }
    : { kind: "change", id: subject.changeID, proposal: saved ? { revision: subject.revision, saved } : { revision: subject.revision } };
  const overviewViewKey = snapshot.services_views[0]?.view_key ?? snapshot.proposal_view_key;
  const evalFailed = snapshot.refresh_state === "failed" && !snapshot.stale;
  // explainedByUpdate is true when a typed design notice already explains
  // why the design could not be evaluated; the generic failure texts stay
  // hidden so the same cause is never explained twice.
  const explainedByUpdate = designUpdateNeeded(snapshot);
  const upgrade = generationUpgradeDiagnostic(snapshot);
  const upgradeText = upgrade === undefined ? null : designCheckPersonText(upgrade, snapshot);
  const designDiagnostics = snapshot.diagnostics.filter((diagnostic) => diagnostic !== upgrade);
  // compileRow is the failed-evaluation card's compile fact, present when
  // a compile_error diagnostic carries the compile location.
  const compileRow = compileFailureRow(snapshot.diagnostics, snapshot);
  const evaluatedTab = resolved.kind === "overview" || resolved.kind === "architecture" || resolved.kind === "contracts";
  const hasSourceFiles = tabHasContent(snapshot, "source");
  const hasDesignDocs = tabHasContent(snapshot, "document");
  return (
    <WorkspaceStage layout="inspect" view="inspect" section={resolved.kind} motionKey={resolved.kind}>
      {subject === undefined ? (
        <header className="inspect-header">
          <nav className="overview-tabs" aria-label="Evaluated design">
            {navigation.map(({ label, view }) => (
              <WorkspaceLink key={view.kind} address={address(view)} onNavigate={onNavigate} current={view.kind === resolved.kind}>
                {label}
              </WorkspaceLink>
            ))}
          </nav>
        </header>
      ) : (
        <DesignStudioHeader
          title={subject.title}
          activeTab={resolved.kind}
          showChanges={hasDesignComparison(snapshot)}
          overviewAddress={overviewAddress}
          designAddress={address}
          onNavigate={onNavigate}
          eyebrow={historical ? (
            <WorkspaceLink variant="quiet" address={back} title={subject.title} onNavigate={onNavigate}>
              Earlier version · Go to latest
            </WorkspaceLink>
          ) : saved ? (
            subject.latestRevision !== undefined && subject.latestRevision !== subject.revision ? (
              <WorkspaceLink
                variant="quiet"
                address={{ kind: "change", id: subject.changeID, proposal: { revision: subject.latestRevision, design: resolved } }}
                title={subject.title}
                onNavigate={onNavigate}
              >
                Agreed version · Go to latest
              </WorkspaceLink>
            ) : (
              <span>Agreed version</span>
            )
          ) : undefined}
          actions={documentHistory}
        />
      )}
      {notice}
      {designNotices == null ? null : <div className="inspect-notices">{designNotices}</div>}
      {snapshot.stale ? <p className="inspect-status" role="status">The latest draft could not be evaluated. Showing the last evaluated design.</p> : null}
      {snapshot.refresh_state === "running" && !snapshot.stale ? <p className="inspect-status" role="status">Evaluating the design…</p> : null}
      {evalFailed && evaluatedTab ? (
        <section className="inspect-status surface-card" role="status" aria-label="Design checks">
          <h2>Design checks</h2>
          {upgradeText !== null ? <p>{upgradeText}</p> :
            explainedByUpdate ? null : <p>This design could not be evaluated.</p>}
          {compileRow === null || upgradeText !== null ? null : (
            <ul><li>{checkRow(compileRow)}</li></ul>
          )}
          {hasSourceFiles || hasDesignDocs ? (
            <div className="workspace-actions">
              {hasSourceFiles ? (
                <WorkspaceLink variant="accent" address={address({ kind: "source" })} onNavigate={onNavigate}>
                  Browse Goa source
                </WorkspaceLink>
              ) : null}
              {hasDesignDocs ? (
                <WorkspaceLink variant="accent" address={address({ kind: "document" })} onNavigate={onNavigate}>
                  Read Design doc
                </WorkspaceLink>
              ) : null}
            </div>
          ) : null}
        </section>
      ) : (
        <>
          {evalFailed && !explainedByUpdate && upgradeText === null ? <p className="inspect-status" role="status">This design could not be evaluated.</p> : null}
          {/* The diagnostics card describes the whole design, so it shows
              above every tab's content, not only All flows: a design with
              no flows lands on Contracts, and the Agreement-blocking
              check must be visible there on first screen. */}
          {upgradeText !== null || (!evalFailed && designDiagnostics.length > 0) ? (
            <div className="inspect-status surface-card">
              <h2>Design checks</h2>
              {upgradeText === null ? null : <p>{upgradeText}</p>}
              {!evalFailed && designDiagnostics.length > 0 ? (
                <>
                  <p>{designCheckLeadLine("current_design")}</p>
                  <ul>{designCheckFactRows(designDiagnostics, snapshot).map((row, index) => <li key={index}>{checkRow(row)}</li>)}</ul>
                </>
              ) : null}
            </div>
          ) : null}
          {resolved.kind === "contracts" ? <ContractsView snapshot={snapshot} address={address} position={resolved} onNavigate={onNavigate}
            onAsk={onQuestion} /> : null}
          {resolved.kind === "source" ? <SourceView snapshot={snapshot} position={resolved} address={address}
            request={request} onRefresh={onRefresh} onNavigate={onNavigate} /> : null}
          {resolved.kind === "document" ? <DesignDocument snapshot={snapshot} address={address} position={resolved}
            request={request} onRefresh={onRefresh}
            flowAddress={subject === undefined || saved ? undefined :
              (walk) => ({ kind: "change", id: subject.changeID, proposal: { revision: subject.revision, walk } })}
            onNavigate={onNavigate} onAsk={onQuestion === undefined ? undefined :
              (file, passage) => onQuestion({ kind: "document", file }, passage)} editing={documentEditing} /> : null}
          {resolved.kind === "changes" ? (
            <DesignChanges
              changes={snapshot.changes}
              embedded={snapshot.embedded_design_changes}
              base={snapshot.compared_with === "confirmed_revision"
                ? "the agreed design"
                : snapshot.base_commit === undefined ? "" : `the checked-out commit (${snapshot.base_commit.slice(0, 7)})`}
              address={address}
              onNavigate={onNavigate}
            />
          ) : null}
          {resolved.kind === "overview" ? (
            <FlowsView
              snapshot={snapshot}
              selectedFlowKey={resolved.flowKey}
              subject={subject}
              openDecisionKeys={openDecisionKeys}
              saved={saved}
              overviewViewKey={overviewViewKey}
              address={address}
              onNavigate={onNavigate}
            />
          ) : null}
          {resolved.kind === "architecture" ? (
            <div className="inspect-record">
              <InspectArchitecture snapshot={snapshot} position={resolved} address={address}
                layout={layout} onNavigate={onNavigate} exportAgreed={exportAgreed}
                reviewOpen={reviewOpen} />
            </div>
          ) : null}
        </>
      )}
    </WorkspaceStage>
  );
}

// InspectArchitecture fits an authored view and provides DDD's single-row View / Find / Arrange toolbar.
function InspectArchitecture({ snapshot, position, address, onNavigate, highlighted, layout, exportAgreed, embedded = false, reviewOpen = false }: {
  snapshot: StudioSnapshot;
  position: Extract<DesignPosition, { kind: "architecture" }>;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  highlighted?: ReadonlySet<string>;
  layout?: LayoutEditor;
  exportAgreed?: AgreedDiagramExport;
  embedded?: boolean;
  reviewOpen?: boolean;
}) {
  const [editing, setEditing] = useState(false);
  const [focusSelectionToken, setFocusSelectionToken] = useState(0);
  const findServiceRef = useRef<HTMLButtonElement | null>(null);
  const suppressFindCloseFocusRef = useRef(false);
  const returnFocusToFindRef = useRef(false);

  useEffect(() => {
    setEditing(false);
  }, [position.viewKey]);
  const listedViews = architectureViews(snapshot, embedded);
  // The empty state reads the same content answer as the landing: the
  // shared predicate normally, and the same underlying list when embedded
  // (which excludes flow diagrams the predicate counts).
  const architectureEmpty = position.viewKey === undefined &&
    (embedded ? listedViews.length === 0 : !tabHasContent(snapshot, "architecture"));
  // An exact link from a document can open a branch without filling the
  // Architecture picker with branches the reader did not select.
  const branchView = !embedded && position.viewKey !== undefined ? snapshot.flows.flatMap((flow) =>
    flow.branches.filter((branch) => branch.diagram_view_key === position.viewKey).map((branch) => ({
      view_key: branch.diagram_view_key, title: flow.title + " · " + branch.label, scope: branch.label,
    })),
  )[0] : undefined;
  const views = [...listedViews, ...(branchView?.view_key === undefined ? [] :
    [{ ...branchView, view_key: branchView.view_key }])];
  const view = position.viewKey === undefined ? views[0] : views.find((item) => item.view_key === position.viewKey);
  const key = position.selection;
  const draft = view === undefined ? null : layout?.draft(view.view_key) ?? null;
  const authored = view !== undefined && snapshot.subject_kind === "repository_head" &&
    [...snapshot.services_views, ...snapshot.system_context_views].some((entry) => entry.view_key === view.view_key);
  const editor = authored ? layout : undefined;
  const selectableServices = snapshot.service_contracts.filter((item) => item.container_key !== undefined);
  const highlightedFlow = position.flowKey === undefined
    ? undefined
    : snapshot.flows.find((flow) => flow.key === position.flowKey);
  const highlightedFlowPath = highlightedFlow === undefined ? undefined : designPath(highlightedFlow, snapshot.trace_ticks);
  const candidateHighlighted = highlighted ?? (
    highlightedFlow === undefined || highlightedFlowPath === undefined
      ? undefined
      : highlightedPath(highlightedFlow, highlightedFlowPath.ticks)
  );
  const effectiveHighlighted = candidateHighlighted !== undefined && candidateHighlighted.size > 0
    ? candidateHighlighted
    : undefined;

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
      {highlightedFlow === undefined || effectiveHighlighted === undefined ? null : (
        <div className="arch-flow-banner" role="status">
          <span>Highlighting flow <strong>{highlightedFlow.title}</strong></span>
          <div className="workspace-actions">
            <WorkspaceLink variant="quiet" address={address({ kind: "overview", flowKey: highlightedFlow.key })} onNavigate={onNavigate}>
              Back to flow
            </WorkspaceLink>
            <WorkspaceLink variant="quiet" address={address({ kind: "architecture", viewKey: view?.view_key })} onNavigate={onNavigate}>
              Clear highlight
            </WorkspaceLink>
          </div>
        </div>
      )}
      {view === undefined ? (
        <>
          <p>{architectureEmpty ? (!designChecked(snapshot)
            ? "The architecture diagram appears once Highbay has checked this design."
            : "The architecture diagram appears once the Architect adds the system's services to the design.")
            : "This diagram is unavailable in the selected design."}</p>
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
          highlightedKeys={effectiveHighlighted}
          dimUnhighlighted={effectiveHighlighted !== undefined}
          selection={{
            key,
            onChange: (selection) => {
              if (selection !== undefined) returnFocusToFindRef.current = false;
              onNavigate(address({ kind: "architecture", viewKey: view.view_key, selection, flowKey: position.flowKey }));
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
          overlayOpen={reviewOpen}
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
function DesignChanges({ changes, embedded, base, address, onNavigate }: {
  changes: StudioChange[];
  embedded: EmbeddedDesignChanges | undefined;
  base: string;
  address: (design: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <section className="record-column" aria-label="Before and after">
      {base === "" ? null : <p className="overview-status">Compared with {base}.</p>}
      {changes.length === 0 && embedded === undefined ? <p className="overview-status">No design changes recorded.</p> : (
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
                <DesignChangeText before={change.before} after={change.after} />
              </article>
            );
          })}
          {embedded?.files.map((file) => {
            const meta = changeLabels[file.change === "modified" ? "changed" : file.change];
            return (
              <article className="change-card" key={file.path}>
                <div className="change-card-head">
                  <Badge variant={meta.variant}>{meta.label}</Badge>
                  <h3>{file.path}</h3>
                  <p className="overview-status">Embedded file · {file.size_bytes.toLocaleString()} bytes</p>
                </div>
                <DesignChangeText before={file.before} after={file.after} plainText={!file.path.endsWith(".md")} />
              </article>
            );
          })}
          {embedded !== undefined && embedded.remaining > 0
            ? <p className="overview-status">{embedded.remaining} more changed embedded files</p>
            : null}
        </div>
      )}
    </section>
  );
}

// DesignChangeText renders complete text when the review includes it.
function DesignChangeText({ before, after, plainText = false }: {
  before: string | undefined;
  after: string | undefined;
  plainText?: boolean;
}) {
  const render = (text: string) => plainText
    ? <pre className="change-file-text">{text}</pre>
    : renderMessageMarkdown(text, { softBreak: "space" });
  if (before !== undefined && after !== undefined) {
    return (
      <dl className="change-diff">
        <div><dt>Before</dt><dd>{render(before)}</dd></div>
        <div><dt>After</dt><dd>{render(after)}</dd></div>
      </dl>
    );
  }
  const text = after ?? before;
  return text === undefined ? null
    : <div className="change-card-body">{render(text)}</div>;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
