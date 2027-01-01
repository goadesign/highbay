// The walk-ready proposal shows the decision and cases beside Architecture
// or the reading detail the person opened.
import React, { useEffect, useRef, useState } from "react";
import {
  Button, DesignDiagram, DesignMarkdown, DesignStudioHeader, FlowStepLane, Icon, Ledger, LedgerRow, LinkButton,
  PillSwitch, returningProposalLink, RowRequestLegend, SplitPane, useDesignNoteReveal, useMountedDesignNoteEditor,
  WorkspaceLink, WorkspaceStage,
  type DesignNoteTarget,
} from "../../ui";
import { designPath, diagramChanges, hasDesignComparison, highlightedPath, startFlow } from "../../domain/design-path";
import type { CorrectionRow, CorrectionTarget } from "../../domain/corrections";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import { addressFromURL, changeRevisionKey, workspaceURL, type DesignPosition, type WalkPosition, type WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import type { StudioFlow, StudioSnapshot } from "../../types";
import type { DesignNoteDraft } from "../../workspace-route";

// ProposalOverviewPlacement names how ProposalView's active presentation hosts
// a proposal-feedback target: via an inline selection on this Overview, via
// navigation to its exact Walk owner when the current Overview presentation
// cannot mount that row, or by explicitly reporting unavailability.
export type ProposalOverviewPlacement =
  | { kind: "detail"; detail: "assumptions" }
  | { kind: "preview_example"; flowKey: string; exampleKey: string }
  | { kind: "preview_flow" }
  | { kind: "flows_list" }
  | { kind: "flows_step"; flowKey: string }
  | { kind: "scope" }
  | { kind: "navigate"; address: WorkspaceAddress }
  | { kind: "unavailable"; reason: string };

// hasProposalAssumption reports whether target identifies an existing step
// assumption on snapshot, shared by initial Assumptions selection and reveal.
export function hasProposalAssumption(
  snapshot: Pick<StudioSnapshot, "flows">,
  target: CorrectionTarget | undefined,
): boolean {
  if (target === undefined || target[0] !== "assumption") return false;
  return snapshot.flows.some((flow) => flow.key === target[1] &&
    flow.steps.some((step) => step.key === target[2] && step.assumptions.includes(target[3])));
}

// proposalOverviewPlacement is the single placement rule owned by ProposalView
// for every proposal-feedback target on the Overview route.
export function proposalOverviewPlacement({
  target, mode = "request", snapshot, walkFlows, showPreview, decisionKey, hasReceipt, hasFeedback, editable = true, walkAddress, overviewAddress,
}: {
  target: CorrectionTarget;
  mode?: "request" | "ask";
  snapshot: StudioSnapshot;
  walkFlows: readonly StudioFlow[];
  showPreview: boolean;
  decisionKey?: string;
  hasReceipt: boolean;
  hasFeedback: boolean;
  editable?: boolean;
  walkAddress: (position: WalkPosition) => WorkspaceAddress;
  overviewAddress: WorkspaceAddress;
}): ProposalOverviewPlacement {
  if (!editable) return { kind: "unavailable", reason: "That item is no longer editable on this revision." };
  if (target[0] === "assumption") {
    if (mode === "ask") return { kind: "unavailable", reason: "That item isn’t editable in this view." };
    return hasProposalAssumption(snapshot, target)
      ? { kind: "detail", detail: "assumptions" }
      : { kind: "unavailable", reason: "That assumption is no longer on this revision." };
  }
  if (target[0] === "scope") {
    if (decisionKey !== undefined || hasReceipt) return { kind: "navigate", address: overviewAddress };
    return hasFeedback ? { kind: "scope" } : { kind: "unavailable", reason: "Change requests aren’t editable in this view." };
  }
  if (target[0] === "example") {
    const flow = snapshot.flows.find((item) => item.key === target[1]);
    if (flow === undefined || !flow.examples.some((item) => item.key === target[2])) {
      return { kind: "unavailable", reason: "That case is no longer on this revision." };
    }
    if (mode === "request" && showPreview && decisionKey === undefined && walkFlows.some((item) => item.key === target[1])) {
      return { kind: "preview_example", flowKey: target[1], exampleKey: target[2] };
    }
    return { kind: "navigate", address: walkAddress({ kind: "flow", flowKey: target[1], path: { kind: "example", key: target[2] } }) };
  }
  if (target[0] === "step") {
    const flow = snapshot.flows.find((item) => item.key === target[1]);
    if (flow === undefined || !flow.steps.some((item) => item.key === target[2])) {
      return { kind: "unavailable", reason: "That step is no longer on this revision." };
    }
    if (mode === "request" && !showPreview && decisionKey === undefined) return { kind: "flows_step", flowKey: target[1] };
    return { kind: "navigate", address: walkAddress({ kind: "flow", flowKey: target[1], stepKey: target[2] }) };
  }
  if (target[0] === "flow") {
    const flow = snapshot.flows.find((item) => item.key === target[1]);
    if (flow === undefined) return { kind: "unavailable", reason: "That flow is no longer on this revision." };
    if (mode === "request" && decisionKey === undefined) {
      if (!showPreview) return { kind: "flows_list" };
      if (walkFlows.some((item) => item.key === target[1])) return { kind: "preview_flow" };
    }
    const walkPath = designPath(flow, snapshot.trace_ticks, undefined);
    if (walkPath !== undefined && walkPath.example === undefined) {
      return { kind: "navigate", address: walkAddress({ kind: "flow", flowKey: target[1] }) };
    }
    return { kind: "unavailable", reason: "That flow isn’t editable in this view." };
  }
  return { kind: "unavailable", reason: "That item isn’t editable in this view." };
}

// isInlineOverviewPlacement reports whether placement mounts its editor
// directly in the current Overview presentation rather than navigating or failing.
export function isInlineOverviewPlacement(placement: ProposalOverviewPlacement): boolean {
  return placement.kind !== "navigate" && placement.kind !== "unavailable";
}

// offPresentationOverviewPlacement returns the active note's placement when
// the current Overview presentation hides its row but the opposite Overview
// presentation has a real inline home for that exact target.
export function offPresentationOverviewPlacement(
  options: Omit<Parameters<typeof proposalOverviewPlacement>[0], "mode"> & {
    readonly activeKey: string;
    readonly sourceAddress?: WorkspaceAddress;
    readonly mountedKey?: string;
    readonly resolvingTarget?: { readonly key: string; readonly mode: "open" | "keep" | "switch" } | null;
  },
): ProposalOverviewPlacement | undefined {
  const current = proposalOverviewPlacement({ ...options, mode: "request" });
  if (isInlineOverviewPlacement(current)) return undefined;
  const other = proposalOverviewPlacement({ ...options, mode: "request", showPreview: !options.showPreview });
  if (!isInlineOverviewPlacement(other)) return undefined;
  const activeHere = options.mountedKey === options.activeKey ||
    (current.kind === "unavailable" && (
      (options.resolvingTarget?.key === options.activeKey && options.resolvingTarget.mode !== "switch") ||
      (options.sourceAddress !== undefined && workspaceURL(options.sourceAddress) === workspaceURL(options.overviewAddress))
    ));
  return activeHere ? current : undefined;
}

// useProposalOverviewReveal coordinates ProposalView's Overview target reveal
// and off-presentation active-request hosting through proposalOverviewPlacement.
export function useProposalOverviewReveal({
  changeID, revision, activeNote, snapshot, walkFlows, showPreview, decisionKey, hasReceipt, hasFeedback, editable,
  walkAddress, overviewAddress, onOpenAssumptions, onNavigate,
}: {
  changeID: string;
  revision: string;
  activeNote: DesignNoteDraft | null;
  snapshot: StudioSnapshot;
  walkFlows: readonly StudioFlow[];
  showPreview: boolean;
  decisionKey?: string;
  hasReceipt: boolean;
  hasFeedback: boolean;
  editable: boolean;
  walkAddress: (position: WalkPosition) => WorkspaceAddress;
  overviewAddress: WorkspaceAddress;
  onOpenAssumptions: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
}): {
  switchTarget: DesignNoteTarget | null;
  activeOffPresentationTarget: CorrectionTarget | undefined;
} {
  const { resolvingTarget, switchTarget, reportRevealUnavailable, advanceDestination } = useDesignNoteReveal();
  const mountedEditor = useMountedDesignNoteEditor(activeNote?.key);
  const targetFor = (note: Pick<DesignNoteDraft, "changeID" | "context"> | null) =>
    note !== null && note.changeID === changeID && note.context.kind === "proposal_feedback" &&
      note.context.revision === revision ? note.context.target : undefined;
  const placementBase = { snapshot, walkFlows, showPreview, decisionKey, hasReceipt, hasFeedback, editable, walkAddress, overviewAddress };
  const activeProposalTarget = activeNote?.context.kind === "proposal_feedback" && activeNote.context.mode === "request"
    ? targetFor(activeNote) : undefined;
  const showOffPresentation = activeNote !== null && activeProposalTarget !== undefined &&
    offPresentationOverviewPlacement({
      ...placementBase, target: activeProposalTarget, activeKey: activeNote.key,
      sourceAddress: activeNote.sourceAddress, mountedKey: mountedEditor?.key, resolvingTarget,
    }) !== undefined;
  const resolvingProposalTarget = targetFor(resolvingTarget);
  const overviewPlacement = resolvingProposalTarget === undefined || resolvingTarget?.context.kind !== "proposal_feedback"
    ? undefined : proposalOverviewPlacement({ ...placementBase, target: resolvingProposalTarget, mode: resolvingTarget.context.mode });
  const placementTarget = overviewPlacement?.kind === "navigate" ? workspaceURL(overviewPlacement.address)
    : overviewPlacement?.kind === "unavailable" ? overviewPlacement.reason
    : overviewPlacement?.kind === "detail" ? overviewPlacement.detail : undefined;
  useEffect(() => {
    if (resolvingTarget === null || resolvingProposalTarget === undefined || overviewPlacement === undefined) return;
    if (showOffPresentation && resolvingTarget.key === activeNote?.key) return;
    if (overviewPlacement.kind === "detail") onOpenAssumptions();
    else if (overviewPlacement.kind === "navigate") {
      advanceDestination(resolvingTarget.key, workspaceURL(overviewPlacement.address));
      onNavigate(overviewPlacement.address);
    } else if (overviewPlacement.kind === "unavailable") reportRevealUnavailable(resolvingTarget.key, overviewPlacement.reason);
  }, [resolvingTarget?.key, overviewPlacement?.kind, placementTarget, showOffPresentation, activeNote?.key,
    onOpenAssumptions, onNavigate, advanceDestination, reportRevealUnavailable]);
  return { switchTarget, activeOffPresentationTarget: showOffPresentation ? activeProposalTarget : undefined };
}

// ActiveOverviewRequest keeps an active change request mounted on Overview
// when another tab swaps Overview to the presentation that hides its row.
export function ActiveOverviewRequest({ subject, request }: { subject: string; request: React.ReactNode }) {
  return (
    <section className="proposal-section" aria-label={`Change request: ${subject}`}>
      <div className="walk-section-head">
        <h2>{subject}</h2>
      </div>
      {request}
    </section>
  );
}

// proposalPreviewSelectionForOpen resolves the active case-pill selection that
// exposes whichever example editor is open or currently being resolved.
function proposalPreviewSelectionForOpen(
  flows: readonly StudioFlow[],
  isOpen?: (target: CorrectionTarget) => boolean,
  resolvingTarget?: DesignNoteTarget | null,
): { flowKey: string; exampleKey: string } | undefined {
  if (resolvingTarget?.context.kind === "proposal_feedback" && resolvingTarget.context.target[0] === "example") {
    const [, flowKey, exampleKey] = resolvingTarget.context.target;
    if (flows.some((item) => item.key === flowKey && item.examples.some((entry) => entry.key === exampleKey))) {
      return { flowKey, exampleKey };
    }
  }
  if (isOpen === undefined) return undefined;
  for (const item of flows) {
    const openExample = item.examples.find((entry) => isOpen(["example", item.key, entry.key]));
    if (openExample !== undefined) return { flowKey: item.key, exampleKey: openExample.key };
  }
  return undefined;
}

// proposalFlowsSelectionForOpen resolves the single ProposalFlows list/detail
// selection that exposes whichever flow or step editor is open or resolving.
function proposalFlowsSelectionForOpen(
  flows: readonly StudioFlow[],
  isCorrectionOpen: (target: CorrectionTarget) => boolean,
  resolvingTarget?: DesignNoteTarget | null,
): { kind: "list" } | { kind: "flow"; flowKey: string } | undefined {
  if (resolvingTarget?.context.kind === "proposal_feedback") {
    const { target } = resolvingTarget.context;
    if (target[0] === "flow" && flows.some((item) => item.key === target[1])) return { kind: "list" };
    if (target[0] === "step" && flows.some((item) => item.key === target[1] && item.steps.some((step) => step.key === target[2]))) {
      return { kind: "flow", flowKey: target[1] };
    }
  }
  if (flows.some((item) => isCorrectionOpen(["flow", item.key]))) return { kind: "list" };
  const owner = flows.find((item) => item.steps.some((step) => isCorrectionOpen(["step", item.key, step.key])));
  return owner === undefined ? undefined : { kind: "flow", flowKey: owner.key };
}

// ProposalPreview distinguishes which examples can become generated tests.
export function ProposalPreview({
  snapshot, flows, questionsToAnswer, walkAddress, readingKey, designAddress, onNavigate,
  qualifiers, correction, decision, activeRequest, metadata = [], boundary, architectWork, detailPane,
}: {
  decision?: React.ReactNode;
  activeRequest?: React.ReactNode;
  snapshot: StudioSnapshot;
  flows: StudioFlow[];
  questionsToAnswer?: ReadonlySet<string>;
  walkAddress: (position: WalkPosition) => WorkspaceAddress;
  readingKey: string;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  qualifiers: ReadonlyMap<StudioFlow, string>;
  correction?: {
    disabled: boolean;
    isOpen: (target: CorrectionTarget) => boolean;
    onToggle: (row: CorrectionRow) => void;
    render: (target: CorrectionTarget) => React.ReactNode;
  };
  metadata?: readonly React.ReactNode[];
  boundary?: React.ReactNode;
  architectWork?: React.ReactNode;
  detailPane?: React.ReactNode;
}) {
  const [picked, setPicked] = useState<{ flowKey: string; exampleKey?: string } | undefined>(() => {
    const href = returningProposalLink(readingKey);
    if (href !== undefined) {
      const destination = addressFromURL(new URL(href).search);
      const walk = destination.kind === "change" ? destination.proposal?.walk : undefined;
      if (walk?.kind === "flow") {
        return { flowKey: walk.flowKey, exampleKey: walk.path?.kind === "example" ? walk.path.key : undefined };
      }
    }
    return proposalPreviewSelectionForOpen(flows, correction?.isOpen);
  });
  const [showUnchanged, setShowUnchanged] = useState(false);
  const { resolvingTarget } = useDesignNoteReveal();
  useEffect(() => {
    if (resolvingTarget === null) return;
    const selection = proposalPreviewSelectionForOpen(flows, correction?.isOpen, resolvingTarget);
    if (selection === undefined) return;
    setPicked((current) => current?.flowKey === selection.flowKey && current.exampleKey === selection.exampleKey
      ? current : selection);
  }, [resolvingTarget?.key, flows]);
  const changed = new Set(flows.map(({ key }) => key));
  const unchanged = snapshot.flows.filter(({ key }) => !changed.has(key));
  const caseFlows = flows.filter((item) => item.examples.length > 0);
  const flowName = (flow: StudioFlow) => [flow.title, qualifiers.get(flow)].filter(Boolean).join(" · ");
  const caseSections = [
    { title: "Cases to check", flows: caseFlows.filter((flow) => flow.complete) },
    {
      title: "Excluded from generated tests",
      hint: "Finish these flows to include their examples.",
      flows: caseFlows.filter((flow) => !flow.complete),
    },
  ];
  const pickedFlow = snapshot.flows.find((item) => item.key === picked?.flowKey);
  const activeFlow = pickedFlow ?? caseFlows[0] ?? flows[0];
  const activeExample = activeFlow?.examples.find((item) => item.key === picked?.exampleKey) ?? activeFlow?.examples[0];
  const path = activeFlow === undefined ? undefined :
    designPath(activeFlow, snapshot.trace_ticks, activeExample === undefined ? undefined : { kind: "example", key: activeExample.key });
  const previewViewKey = snapshot.proposal_view_key ?? snapshot.services_views[0]?.view_key ?? snapshot.system_context_views[0]?.view_key;
  return (
    <div className="proposal-preview">
      <SplitPane
        storageKey="highbay:design-overview-split"
        layout="content"
        defaultRatio={0.56}
        minRatio={0.34}
        maxRatio={0.72}
        label="Resize design overview and architecture panes"
        primary={
          <div className="walk-ready-main">
          {decision === undefined ? null : <div className="proposal-decision">{decision}</div>}
          {activeRequest}
        {caseSections.filter((section) => section.flows.length > 0).map((section) => (
          <section key={section.title} className="proposal-section" aria-label={section.title}>
            <div className="walk-section-head">
              <h2>{section.title}</h2>
              {section.hint === undefined ? null : <p>{section.hint}</p>}
            </div>
            <div className="walk-cases-list">
              {section.flows.map((item) => {
                const show = item.key === activeFlow?.key && activeExample !== undefined ? activeExample : item.examples[0];
                if (show === undefined) return null;
                const flowAssumptions = item.steps.flatMap((step) => step.assumptions);
                const name = flowName(item);
                const exampleName = (example: typeof show) => item.examples.filter(({ title }) => title === example.title).length > 1
                  ? `${example.title} · ${example.key}` : example.title;
                const row: CorrectionRow = {
                  target: ["example", item.key, show.key], subject: `${name} · ${exampleName(show)}`,
                };
                const caseBox = correction?.render(row.target);
                return (
                  <article key={item.key} className="walk-case-card" data-lit={item.key === activeFlow?.key || undefined}>
                    <div className="walk-case-head">
                      <h3>{name}</h3>
                      {item.examples.length > 1 ? (
                        <PillSwitch label={name} options={item.examples.map((entry) => ({
                          key: entry.key,
                          label: exampleName(entry),
                          selected: entry.key === show.key,
                          onSelect: () => setPicked({ flowKey: item.key, exampleKey: entry.key }),
                        }))} />
                      ) : null}
                    </div>
                    <p className="walk-outcome">
                      {show.input} <span className="walk-result"><span className="walk-then" aria-hidden="true">→</span> <strong>{show.expect}</strong></span>
                    </p>
                    {flowAssumptions.length === 0 ? null : (
                      <p className="walk-assumed"><strong>Assumed:</strong> {flowAssumptions[0]}</p>
                    )}
                    <div className="walk-card-actions">
                      {correction === undefined ? null : <LinkButton
                        variant="text"
                        aria-label={`Request a change to ${row.subject}`}
                        aria-expanded={correction.isOpen(row.target)}
                        disabled={correction.disabled}
                        onClick={() => correction.onToggle(row)}
                      >
                        <Icon name="request" /> Request a change
                      </LinkButton>}
                      <WorkspaceLink label={`Walk this flow: ${row.subject}`} variant="accent" proposalLink
                        address={walkAddress({ kind: "flow", flowKey: item.key, path: { kind: "example", key: show.key } })}
                        onNavigate={onNavigate}>
                        Walk this flow <Icon name="arrow" />
                      </WorkspaceLink>
                    </div>
                    {caseBox === undefined ? null : <div className="row-request-slot">{caseBox}</div>}
                  </article>
                );
              })}
            </div>
          </section>
        ))}
        <section className="proposal-section" aria-label="Flows">
          <div className="walk-section-head">
            <h2>{snapshot.compared_with === "none" ? "Flows" : "Changed flows"} <small>{flows.length}</small></h2>
            {correction === undefined ? null : <RowRequestLegend />}
          </div>
          <div className="overview-lanes" aria-label="Flows">
            {flows.map((item) => {
              const row: CorrectionRow = { target: ["flow", item.key], subject: flowName(item) };
              return (
                <FlowStepLane
                  key={item.key}
                  flow={item}
                  snapshot={snapshot}
                  openDecisionKeys={questionsToAnswer}
                  heading={<WorkspaceLink address={walkAddress(startFlow(item))} onNavigate={onNavigate} variant="accent" proposalLink>{row.subject}</WorkspaceLink>}
                  contractAddress={(serviceKey) => designAddress({ kind: "contracts", serviceKey })}
                  designAddress={designAddress}
                  correction={correction === undefined ? undefined : {
                    label: "Request a change to " + row.subject,
                    expanded: correction.isOpen(row.target),
                    disabled: correction.disabled,
                    onClick: () => correction.onToggle(row),
                  }}
                  request={correction?.render(row.target)}
                  onNavigate={onNavigate}
                />
              );
            })}
          </div>
          {unchanged.length === 0 ? null : <div className="walk-unchanged">
            <Button variant="ghost" aria-controls="proposal-unchanged-flows" aria-expanded={showUnchanged}
              onClick={() => setShowUnchanged(!showUnchanged)}>
              {showUnchanged
                ? "Hide unchanged"
                : `${unchanged.length} unchanged ${unchanged.length === 1 ? "flow" : "flows"} · Show unchanged`}
            </Button>
            <div hidden={!showUnchanged} id="proposal-unchanged-flows">
              <Ledger label="Unchanged flows">
                {unchanged.map((item) => <LedgerRow key={item.key}>
                  <WorkspaceLink address={designAddress({ kind: "overview", flowKey: item.key })}
                    onNavigate={onNavigate}>{flowName(item)}</WorkspaceLink>
                </LedgerRow>)}
              </Ledger>
            </div>
          </div>}
        </section>
        {metadata.length === 0 ? null : (
          <nav className="walk-foot" aria-label="Design details">{metadata}</nav>
        )}
        {boundary === undefined ? null : (
          <section className="proposal-section">
            <h2>System boundary</h2>
            <div className="surface-card">{boundary}</div>
          </section>
        )}
          </div>
        }
        secondary={detailPane !== undefined ? <div className="dp-slot">{detailPane}</div> :
          previewViewKey === undefined && architectWork === undefined ? undefined : (
            <>
              {previewViewKey === undefined ? null : <aside className="overview-pane" aria-label="Architecture">
                <div className="overview-pane-head">
                  <h2>Architecture</h2>
                  <WorkspaceLink variant="accent" address={designAddress({ kind: "architecture" })}
                    onNavigate={onNavigate} proposalLink>Open architecture <Icon name="arrow" /></WorkspaceLink>
                </div>
                <DesignDiagram embedded scope={snapshot.proposal_view_key !== undefined ? "Design scope" : "Whole system"} snapshot={snapshot} viewKey={previewViewKey}
                  address={designAddress} onNavigate={onNavigate}
                  diffMarks={diagramChanges(snapshot)} highlightedKeys={pickedFlow === undefined || path === undefined ? undefined : highlightedPath(pickedFlow, path.ticks)} />
              </aside>}
              {architectWork}
            </>
          )
        }
      />
    </div>
  );
}

// ProposalWalkLink opens the first changed flow from either proposal Overview.
export function ProposalWalkLink({ flows, comparison, walkAddress, onNavigate }: {
  flows: readonly StudioFlow[];
  comparison: StudioSnapshot["compared_with"];
  walkAddress: (position: WalkPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const first = flows[0];
  if (first === undefined) return null;
  return (
    <WorkspaceLink address={walkAddress(startFlow(first))} onNavigate={onNavigate} variant="accent" proposalLink>
      {comparison === "none" ? "Walk the design" : "Walk what changed"} · {flows.length} {flows.length === 1 ? "flow" : "flows"}
      <Icon name="arrow" />
    </WorkspaceLink>
  );
}

// SavedProposalOverview keeps the original Walk launchers, cases, and design tabs
// available when Back returns to a proposal replaced by a newer revision.
export function SavedProposalOverview({
  changeID, revision, title, snapshot, historyAction, onNavigate,
}: {
  changeID: string;
  revision: string;
  title: string;
  snapshot: StudioSnapshot;
  historyAction?: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const version = { revision, saved: true } as const;
  const overviewAddress: WorkspaceAddress = { kind: "change", id: changeID, proposal: version };
  const walkAddress = (walk: WalkPosition): WorkspaceAddress => ({
    kind: "change", id: changeID, proposal: { ...version, walk },
  });
  const designAddress = (design: DesignPosition): WorkspaceAddress => ({
    kind: "change", id: changeID, proposal: { ...version, design },
  });
  const readingKey = changeRevisionKey({ change_id: changeID, request_revision: revision });
  const flowKeys = new Set(snapshot.proposal_flow_keys);
  const flows = snapshot.flows.filter((flow) => flowKeys.has(flow.key));
  const boundary = snapshot.design_docs.markdown_files["docs/design/boundary/report.md"];
  return (
    <WorkspaceStage layout="overview" view="proposal" readyWalk proposalReadingKey={readingKey}>
      <DesignStudioHeader title={title} proposalArrival={`review:${readingKey}`}
        activeTab="overview" showChanges={hasDesignComparison(snapshot)} overviewAddress={overviewAddress}
        designAddress={designAddress} onNavigate={onNavigate} actions={historyAction} />
      <ProposalPreview snapshot={snapshot} flows={flows}
        decision={flows.length === 0 ? undefined : (
          <ProposalWalkLink flows={flows} comparison={snapshot.compared_with}
            walkAddress={walkAddress} onNavigate={onNavigate} />
        )}
        walkAddress={walkAddress} readingKey={readingKey} designAddress={designAddress}
        onNavigate={onNavigate} qualifiers={flowTitleQualifiers(snapshot.flows, (flow) => flow.key)}
        boundary={boundary === undefined ? undefined : (
          <DesignMarkdown markdown={boundary} file="docs/design/boundary/report.md" snapshot={snapshot}
            address={designAddress} flowAddress={walkAddress} onNavigate={onNavigate} baseHeadingLevel={3} surface="card" />
        )} />
    </WorkspaceStage>
  );
}

// ProposalFlows lists a proposal's flows, each with its request icon, and
// opens the one flow the person picks in the list's place. A question's flow
// stays beside its question, so the list never repeats it. The icon's legend
// shows while the list or the opened flow's steps offer the icon; a draft flow
// with no steps has none. A title press starts the reader at that flow's
// heading, and All flows returns to that flow's title or, when the flow is
// gone, to the list's heading.
export function ProposalFlows({ flows, qualifiers, disabled, isCorrectionOpen, onToggleCorrection, renderCorrectionBox }: {
  flows: StudioFlow[];
  qualifiers: ReadonlyMap<StudioFlow, string>;
  disabled: boolean;
  isCorrectionOpen: (target: CorrectionTarget) => boolean;
  onToggleCorrection: (row: CorrectionRow) => void;
  renderCorrectionBox: (target: CorrectionTarget) => React.ReactNode | undefined;
}) {
  const [flowKey, setFlowKey] = useState<string | undefined>(() => {
    const initial = proposalFlowsSelectionForOpen(flows, isCorrectionOpen);
    return initial?.kind === "flow" ? initial.flowKey : undefined;
  });
  const { resolvingTarget } = useDesignNoteReveal();
  useEffect(() => {
    if (resolvingTarget === null) return;
    const selection = proposalFlowsSelectionForOpen(flows, isCorrectionOpen, resolvingTarget);
    if (selection === undefined) return;
    const next = selection.kind === "flow" ? selection.flowKey : undefined;
    setFlowKey((current) => current === next ? current : next);
  }, [resolvingTarget?.key, flows]);
  const heading = useRef<HTMLHeadingElement>(null);
  // titles holds each listed flow's title button by flow key, because two
  // flows can render the same words ("Review · Returns" as a title, or as
  // "Review" qualified by its Returns story).
  const titles = useRef(new Map<string, HTMLButtonElement>());
  const flowName = (item: StudioFlow) => [item.title, qualifiers.get(item)].filter(Boolean).join(" · ");
  const flow = flows.find((item) => item.key === flowKey);

  function openFlow(key: string) {
    setFlowKey(key);
    window.requestAnimationFrame(() => {
      heading.current?.scrollIntoView({ block: "start", inline: "nearest" });
      heading.current?.focus({ preventScroll: true });
    });
  }

  function showAllFlows(key: string) {
    setFlowKey(undefined);
    window.requestAnimationFrame(() => {
      const title = titles.current.get(key);
      const target = title ?? heading.current;
      target?.scrollIntoView({ block: title === undefined ? "start" : "center", inline: "nearest" });
      target?.focus({ preventScroll: true });
    });
  }

  return (
    <section className="proposal-section">
      <div className="section-heading">
        <h2 ref={heading} tabIndex={-1}>{flow === undefined ? "Flows" : flowName(flow)}</h2>
        {flow === undefined ? null : (
          <LinkButton variant="text" onClick={() => showAllFlows(flow.key)}>All flows</LinkButton>
        )}
      </div>
      {flow === undefined || flow.steps.length > 0 ? <RowRequestLegend /> : null}
      {flow === undefined ? (
        <Ledger label="Flows">
          {flows.map((item) => {
            const row: CorrectionRow = { target: ["flow", item.key], subject: flowName(item) };
            const qualifier = qualifiers.get(item);
            return (
              <LedgerRow
                key={item.key}
                correction={{
                  label: "Request a change to " + row.subject,
                  expanded: isCorrectionOpen(row.target),
                  disabled,
                  onClick: () => onToggleCorrection(row),
                }}
                request={renderCorrectionBox(row.target)}
              >
                <LinkButton variant="text" aria-label={row.subject} onClick={() => openFlow(item.key)} ref={(title) => {
                  if (title === null) return;
                  titles.current.set(item.key, title);
                  return () => { titles.current.delete(item.key); };
                }}>{item.title}</LinkButton>
                {qualifier === undefined ? null : <p className="highbay-muted">{qualifier}</p>}
                {item.description === undefined ? null : <p>{item.description}</p>}
              </LedgerRow>
            );
          })}
        </Ledger>
      ) : (
        <ProposalFlow
          flow={flow}
          flowName={flowName(flow)}
          disabled={disabled}
          isCorrectionOpen={isCorrectionOpen}
          onToggleCorrection={onToggleCorrection}
          renderCorrectionBox={renderCorrectionBox}
        />
      )}
    </section>
  );
}

// ProposalFlow preserves the actual causal predecessors and authored branch labels.
export function ProposalFlow({ flow, flowName, disabled, isCorrectionOpen, onToggleCorrection, renderCorrectionBox }: {
  flow: StudioFlow;
  flowName: string;
  disabled: boolean;
  isCorrectionOpen: (target: CorrectionTarget) => boolean;
  onToggleCorrection: (row: CorrectionRow) => void;
  renderCorrectionBox: (target: CorrectionTarget) => React.ReactNode | undefined;
}) {
  const stepNames = new Map(flow.steps.map((step) => [step.key, step.summary]));
  return (
    <>
      <Ledger label={flowName}>
        {flow.steps.map((step, index) => {
          const row: CorrectionRow = { target: ["step", flow.key, step.key],
            subject: `${flowName} · Step ${index + 1}: ${step.summary}` };
          return (
            <LedgerRow
              key={step.key}
              index={index + 1}
              correction={{
                label: "Request a change to " + row.subject,
                expanded: isCorrectionOpen(row.target),
                disabled,
                onClick: () => onToggleCorrection(row),
              }}
              request={renderCorrectionBox(row.target)}
            >
              <strong>{step.summary}</strong>
              {step.branch_label !== undefined && step.branch_label !== flow.steps[index - 1]?.branch_label ? (
                <p>{formatBranchLabel(step.branch_label)}</p>
              ) : null}
              {step.after.length === 0 ? null : (
                <p>After {step.after.map((key) => stepNames.get(key) ?? key).join(" and ")}</p>
              )}
              {step.assumptions.length === 0 ? null : <p>{step.assumptions.map((item) => `Assumed · ${item}`).join(" · ")}</p>}
            </LedgerRow>
          );
        })}
      </Ledger>
      {flow.examples.length === 0 ? null : <div className="proposal-section">
        <h3>Examples</h3>
        <Ledger label="Examples">
          {flow.examples.map((example) => (
            <LedgerRow key={example.key}><strong>{example.title}</strong><p>{example.input}</p><p>{example.expect}</p></LedgerRow>
          ))}
        </Ledger>
      </div>}
    </>
  );
}
