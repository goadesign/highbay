// Inspect reads the evaluated architecture, flows, contracts, and documents of one revision.
import React, { useEffect, useRef, useState } from "react";
import {
  architectureViews, evaluationFailureRow, designChangePosition, designCheckFactRows, designCheckLeadLine, designChecked, designPath,
  diagramChanges, firstContentDesignPosition, hasDesignComparison, highlightedPath, tabHasContent, uncheckedDesignText,
  type DesignCheckRow,
} from "../../domain/design-path";
import { findContainingViewKey } from "../../domain/decision-deltas";
import {
  arrangementNames, classifyDiagramLayoutDraft, overlayViewLayout, removesSavedPositions,
  type DiagramLayoutDraftState, type DiagramLayoutEditor,
} from "../../domain/diagram-layout-draft";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import {
  Badge, Button, DesignCheckLocation, DesignDiagram, DesignStudioHeader, DiscardButton, DiscardedNotice,
  Ledger, LedgerRow, Select, useDiscardUndo, WorkspaceLink, WorkspaceStage, WorkspaceWriteButton, renderMessageMarkdown,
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
  layout?: DiagramLayoutEditor;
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
  // included. When the design has a dependency floor blocker, the host has
  // supplied the card that explains the failed check, and InspectView
  // suppresses its generic could-not-be-evaluated texts.
  designNotices?: React.ReactNode;
  historical?: boolean;
  reviewOpen?: boolean;
  activeTabRef?: React.Ref<HTMLAnchorElement>;
}


const changeLabels: Record<StudioChange["change"], { label: string; variant: "success" | "accent" | "destructive" }> = {
  added: { label: "Added", variant: "success" },
  changed: { label: "Changed", variant: "accent" },
  removed: { label: "Removed", variant: "destructive" },
};

// InspectView keeps project links and proposal links tied to their separate evaluated designs.
export function InspectView({ snapshot, request, onRefresh, position, subject, openDecisionKeys, layout, onNavigate, onQuestion,
  documentEditing, documentHistory, notice, designNotices, historical, onResolveLanding, reviewOpen,
  activeTabRef }: InspectViewProps) {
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
  // A different revision must open its own design rather than reuse a
  // repository address that was authorized for the version on screen.
  const latestPosition: DesignPosition = resolved.kind === "document" && resolved.repositoryCommit !== undefined
    ? { kind: "document" } : resolved;
  const latestAddress: WorkspaceAddress | undefined = subject?.latestRevision === undefined ? undefined :
    { kind: "change", id: subject.changeID, proposal: { revision: subject.latestRevision, design: latestPosition } };
  const back: WorkspaceAddress = latestAddress ??
    (subject === undefined ? { kind: "project" } : { kind: "change", id: subject.changeID });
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
  const explainedByUpdate = snapshot.dependency_floor_block !== undefined;
  const failureRow = evaluationFailureRow(snapshot.diagnostics, snapshot);
  const evaluatedTab = resolved.kind === "overview" || resolved.kind === "architecture" || resolved.kind === "contracts";
  const hasSourceFiles = tabHasContent(snapshot, "source");
  const hasDesignDocs = tabHasContent(snapshot, "document");

  // checkRow renders one Design checks fact with where the check found it,
  // opening that place in this design when it holds the document. The
  // diagnostic's own message is the Architect's text and never prints.
  const checkRow = (row: DesignCheckRow) => <>{row.fact}{row.source === null ? null : (
    <DesignCheckLocation file={row.source.file} line={row.source.line} snapshot={snapshot}
      edits={documentEditing} address={address} onNavigate={onNavigate} />
  )}</>;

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
          activeTabRef={activeTabRef}
          showChanges={hasDesignComparison(snapshot)}
          overviewAddress={overviewAddress}
          designAddress={address}
          onNavigate={onNavigate}
          eyebrow={historical ? (
            <WorkspaceLink variant="quiet" address={back} title={subject.title} onNavigate={onNavigate}>
              Earlier version · Go to latest
            </WorkspaceLink>
          ) : saved && snapshot.subject_kind === "confirmed" ? (
            latestAddress !== undefined && subject.latestRevision !== subject.revision ? (
              <WorkspaceLink
                variant="quiet"
                address={latestAddress}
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
          {explainedByUpdate ? null : <p>This design could not be evaluated.</p>}
          {failureRow === null ? null : (
            <ul><li>{checkRow(failureRow)}</li></ul>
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
          {evalFailed && !explainedByUpdate ? <p className="inspect-status" role="status">This design could not be evaluated.</p> : null}
          {/* The diagnostics card describes the whole design, so it shows
              above every tab's content, not only All flows: a design with
              no flows lands on Contracts, and the Agreement-blocking
              check must be visible there on first screen. */}
          {!evalFailed && snapshot.diagnostics.length > 0 ? (
            <div className="inspect-status surface-card">
              <h2>Design checks</h2>
              <p>{designCheckLeadLine("current_design")}</p>
              <ul>{designCheckFactRows(snapshot.diagnostics, snapshot).map((row, index) => <li key={index}>{checkRow(row)}</li>)}</ul>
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
              (file, passage, section) => onQuestion({ kind: "document", file, section }, passage)} editing={documentEditing} /> : null}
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
              focusedAction={resolved.stepKey === undefined || resolved.focusTool === undefined ? undefined
                : { stepKey: resolved.stepKey, tool: resolved.focusTool }}
              focusedUnusedTool={resolved.stepKey === undefined ? resolved.focusTool : undefined}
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
                layout={layout} onNavigate={onNavigate}
                reviewOpen={reviewOpen} />
            </div>
          ) : null}
        </>
      )}
    </WorkspaceStage>
  );
}

// InspectArchitecture fits an authored view and provides DDD's single-row View / Find / Arrange toolbar.
function InspectArchitecture({ snapshot, position, address, onNavigate, highlighted, layout, embedded = false, reviewOpen = false }: {
  snapshot: StudioSnapshot;
  position: Extract<DesignPosition, { kind: "architecture" }>;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  highlighted?: ReadonlySet<string>;
  layout?: DiagramLayoutEditor;
  embedded?: boolean;
  reviewOpen?: boolean;
}) {
  const [editing, setEditing] = useState(false);
  // previewed is the arrangement the person opened over a saved layout that has
  // changed. The preview ends when either of the two changes.
  const [previewed, setPreviewed] = useState<{ edit: number; layoutDigest: string }>();
  const [focusSelectionToken, setFocusSelectionToken] = useState(0);
  const [discardError, setDiscardError] = useState<{ place: string; message: string }>();
  const arrangeRef = useRef<HTMLButtonElement | null>(null);
  const saveRef = useRef<HTMLButtonElement>(null);
  const previewRef = useRef<HTMLButtonElement>(null);
  const arrangementsRef = useRef<HTMLButtonElement | null>(null);
  const findServiceRef = useRef<HTMLButtonElement | null>(null);
  const suppressFindCloseFocusRef = useRef(false);
  const returnFocusToFindRef = useRef(false);

  const listedViews = architectureViews(snapshot, embedded);
  // The empty state reads the same content answer as the landing: the
  // shared predicate normally, and the same underlying list when embedded
  // (which excludes flow diagrams the predicate counts).
  const architectureEmpty = position.viewKey === undefined &&
    (embedded ? listedViews.length === 0 : !tabHasContent(snapshot, "architecture"));
  // An exact link from a document can open a branch without filling the
  // Architecture picker with branches the reader did not select.
  const branchView = !embedded && position.viewKey !== undefined ? snapshot.flows.flatMap((flow) =>
    flow.branches.filter((branch) => branch.diagram_view_key === position.viewKey).map((branch) => {
      const label = formatBranchLabel(branch.label);
      return { view_key: branch.diagram_view_key, title: flow.title + " · " + label, scope: label, authored: false };
    }),
  )[0] : undefined;
  const views = [...listedViews, ...(branchView?.view_key === undefined ? [] :
    [{ ...branchView, view_key: branchView.view_key }])];
  const hasViewPicker = views.length > 1;
  const view = position.viewKey === undefined ? views[0] : views.find((item) => item.view_key === position.viewKey);
  const headCommit = snapshot.head_commit;
  const arrangementPlace = JSON.stringify([headCommit, view?.view_key]);
  const undo = useDiscardUndo(arrangementPlace);
  if (discardError !== undefined && discardError.place !== arrangementPlace) setDiscardError(undefined);
  const layoutDigest = snapshot.layout_digest;
  const savedViewDigest = view === undefined ? "" : snapshot.view_layout_digests?.[view.view_key] ?? "";
  const editor = view?.authored && snapshot.subject_kind === "repository_head" &&
    headCommit !== undefined && layoutDigest !== undefined ? layout : undefined;
  const arrangements = editor === undefined || view === undefined || headCommit === undefined
    ? undefined : editor.read({ commit: headCommit, viewKey: view.view_key }, snapshot.layout_json);
  const drawn = arrangements?.drawn;
  const activeSave = editor?.saving() ?? null;
  const isSaving = activeSave !== null && activeSave.commit === headCommit && activeSave.viewKey === view?.view_key;
  const previewing = previewed !== undefined && previewed.edit === drawn?.edit && previewed.layoutDigest === layoutDigest;
  // While a save runs, the file can already hold the arrangement that this page
  // has not read yet. The diagram and its controls stay as the person left them.
  const draftState: DiagramLayoutDraftState = view === undefined || drawn === undefined ? { kind: "none" }
    : isSaving && drawn.draft !== null ? { kind: previewing ? "conflict" : "current", draft: drawn.draft }
    : classifyDiagramLayoutDraft({
      savedLayoutJSON: snapshot.layout_json,
      viewKey: view.view_key,
      savedViewDigest,
      draft: drawn.draft,
    });
  const pendingDraft = draftState.kind === "current" || draftState.kind === "conflict" ? draftState.draft : null;
  // shownDraft is the arrangement on screen; null means the saved layout is.
  const shownDraft = draftState.kind === "conflict" && !previewing ? null : pendingDraft;
  // targetDraft is the arrangement the controls act on. Without a list there is
  // only one, so they also reach it while the saved layout is on screen.
  const targetDraft = arrangements?.listed === true ? shownDraft : pendingDraft;
  const layoutRefusals = drawn === undefined || editor === undefined ? [] : editor.refusals(drawn.diagram);
  const layoutNotice = drawn === undefined || editor === undefined || layoutRefusals.length > 0
    ? null : editor.notice(drawn.diagram);
  // Unsaved moves belong to one diagram of one commit, so arranging ends when
  // either changes or when an external edit creates a conflict on this view.
  useEffect(() => { setEditing(false); }, [headCommit, view?.view_key]);
  useEffect(() => {
    if (draftState.kind === "conflict") setEditing(false);
  }, [layoutDigest, draftState.kind]);
  useEffect(() => {
    if (draftState.kind === "matched" && editor !== undefined && drawn !== undefined) {
      editor.onMatched(drawn);
    }
  }, [draftState.kind, editor, drawn?.edit]);
  const key = position.selection;
  const drawnLayout = view === undefined ? "{}" : overlayViewLayout(
    snapshot.layout_json,
    view.view_key,
    shownDraft?.layout ?? null,
  );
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
      {embedded || (!hasViewPicker && editor === undefined && selectableServices.length < 2) ? null : (
        <div className="arch-toolbar">
          {!hasViewPicker ? null : (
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
          )}
          {selectableServices.length < 2 || view === undefined ? null : (
            <Select
              triggerRef={findServiceRef}
              size="sm"
              aria-label="Find a service"
              value={selectableServices.some((item) => item.container_key === key) ? key ?? "" : ""}
              options={[
                { value: "", label: "Find a service…" },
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
          )}
          {editor === undefined || arrangements === undefined || drawn === undefined || layoutDigest === undefined ? null : (
            <div className="workspace-actions">
              {!arrangements.listed ? null : (
                <Select
                  triggerRef={arrangementsRef}
                  size="sm"
                  aria-label="Arrangement"
                  value={shownDraft?.id ?? ""}
                  disabled={isSaving}
                  options={[
                    { value: "", label: "Saved layout" },
                    ...arrangementNames(arrangements.unsaved).map((label, index) => ({
                      value: arrangements.unsaved[index].id, label,
                      detail: editor.tabOnly(arrangements.unsaved[index]) ? "Only in this tab" : undefined,
                    })),
                  ]}
                  onValueChange={(id) => {
                    const chosen = arrangements.unsaved.find((draft) => draft.id === id) ?? null;
                    setPreviewed({ edit: editor.onChoose(drawn.diagram, chosen), layoutDigest });
                  }}
                />
              )}
              {draftState.kind !== "conflict" ? null : (
                <>
                  <p role="status">
                    {previewing
                      ? "Previewing your unsaved arrangement. Saving replaces the saved layout."
                      : layoutRefusals.some(({ conflict }) => conflict) ? "Showing the saved layout."
                        : "The saved layout changed since you started arranging. Showing the saved layout."}
                  </p>
                  {arrangements.listed ? null : (
                    <Button ref={previewRef} variant="secondary" disabled={isSaving}
                      onClick={() => setPreviewed(previewing ? undefined : { edit: drawn.edit, layoutDigest })}>
                      {previewing ? "Show saved layout" : "Preview my arrangement"}
                    </Button>
                  )}
                </>
              )}
              {draftState.kind === "conflict" && targetDraft !== null ? null : (
                <Button ref={arrangeRef} variant="secondary" disabled={isSaving} aria-pressed={editing}
                  onClick={() => {
                    // Beside the list, arranging starts from what is on screen.
                    if (draftState.kind === "conflict") editor.onChoose(drawn.diagram, null);
                    setEditing(!editing);
                  }}>
                  {editing ? "Finish arranging" : "Arrange layout"}
                </Button>
              )}
              {shownDraft === null ? null : (
                <WorkspaceWriteButton ref={saveRef} variant="primary" disabled={activeSave !== null}
                  onClick={() => editor.onSave(drawn, layoutDigest)}>
                  {isSaving ? "Saving…" : draftState.kind === "conflict" ? "Save my arrangement" : "Save layout"}
                </WorkspaceWriteButton>
              )}
              {targetDraft === null || (draftState.kind !== "conflict" && !arrangements.listed) ? null : (
                <DiscardButton undo={undo} disabled={isSaving} discard={() => {
                  const result = editor.onDiscard(drawn);
                  if (typeof result === "string") {
                    setDiscardError({ place: arrangementPlace, message: result === "blocked"
                      ? "This browser couldn’t discard your arrangement."
                      : "The arrangement changed in another tab. Choose the arrangement again to see the latest copy." });
                    return undefined;
                  }
                  setDiscardError(undefined);
                  setEditing(false);
                  setPreviewed(undefined);
                  return {
                    slot: result.draft.id, name: "Arrangement", words: result.draft.layout,
                    // The restored draft keeps its original base. The toolbar compares
                    // it with the latest digest before showing any of its positions.
                    restore: result.restore,
                    control: () => saveRef.current ?? previewRef.current ?? arrangementsRef.current ?? arrangeRef.current,
                  };
                }}>
                  Discard my arrangement
                </DiscardButton>
              )}
              <DiscardedNotice undo={undo} />
              {discardError === undefined ? null : <p role="alert" className="workspace-error">{discardError.message}</p>}
              {targetDraft === null || !editor.tabOnly(targetDraft) ? null : (
                <p role="status">This arrangement is only kept in this tab. Reloading or closing this tab loses it.</p>
              )}
              {shownDraft === null || view === undefined ||
                !removesSavedPositions(snapshot.layout_json, view.view_key, shownDraft.layout) ? null : (
                <p role="status">
                  Saving removes some positions from the file. To keep a copy, back up <code>diagram/layout.json</code> first.
                </p>
              )}
              {layoutRefusals.filter(({ unconfirmed }) => !unconfirmed).length === 0 ? null : (
                <div className="workspace-error">
                  {layoutRefusals.filter(({ unconfirmed }) => !unconfirmed).map(({ attempt, message, earlier }) => earlier
                    ? <p key={attempt}><strong>Earlier save:</strong> {message}</p>
                    : <p key={attempt} role="alert">{message}</p>)}
                </div>
              )}
              {layoutRefusals.filter(({ unconfirmed }) => unconfirmed).map(({ attempt, message }) =>
                <p key={attempt} role="status">{message}</p>)}
              {layoutNotice === null ? null : <p role="status">{layoutNotice}</p>}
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
            ? uncheckedDesignText(snapshot, "The architecture diagram appears once Highbay has checked this design.")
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
          header={embedded ? undefined : {
            caption: hasViewPicker && view.title === view.scope ? null : view.scope,
            actionVariant: "secondary",
          }}
          showSource={!embedded && Object.keys(snapshot.design_docs.source_files).some((file) => file.endsWith(".go"))}
          address={address}
          onNavigate={onNavigate}
          arrangement={{
            shown: drawnLayout,
            editing,
            onChange: editing && editor !== undefined && drawn !== undefined
              ? (changedViewKey, value) => {
                  if (changedViewKey !== view.view_key) return;
                  undo.withdraw();
                  setDiscardError(undefined);
                  editor.onChange(drawn, savedViewDigest, value);
                }
              : undefined,
          }}
          diffMarks={diagramChanges(snapshot)}
          highlightedKeys={effectiveHighlighted}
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
