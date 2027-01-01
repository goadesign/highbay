// Walk the evaluated design one flow at a time, including parallel steps and joins.
import React, { useEffect, useRef, useState } from "react";
import type { CorrectionRow } from "../../domain/corrections";
import { designPath, designPathForStep, highlightedPath, startFlow } from "../../domain/design-path";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import { workspaceURL, type DesignPosition, type WalkPosition, type WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import {
  Button, DesignDiagram, DesignMarkdown, FlowActions, Ledger, LedgerRow, LinkButton, PillSwitch, Popover, SplitPane, useDesignNoteReveal, WorkspaceLink, WorkspaceStage,
} from "../../ui";
import type { StudioFlow, StudioSnapshot } from "../../types";

interface WalkViewProps {
  changeID: string;
  revision: string;
  saved?: true;
  earlier?: boolean;
  overviewAddress: WorkspaceAddress;
  position: WalkPosition;
  flows: StudioFlow[];
  snapshot: StudioSnapshot;
  agreement?: (closing: boolean) => React.ReactNode;
  agreementHasChoices?: boolean;
  agreementReview?: React.ReactNode;
  agreementDescribesFlow?: boolean;
  reviewRecovery?: React.ReactNode;
  note?: React.ReactNode;
  disabled: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  feedback?: WalkFeedback;
}

type WalkFeedback = (row: CorrectionRow, position: WalkPosition, branch?: string) => React.ReactNode;

// WalkView reads a saved proposal without recording a review or changing the design.
export function WalkView({ changeID, revision, saved, earlier, overviewAddress, position, flows, snapshot, agreement, agreementHasChoices, agreementReview, agreementDescribesFlow, reviewRecovery, note, disabled, onNavigate, feedback }: WalkViewProps) {
  const designAddress = (design: DesignPosition): WorkspaceAddress =>
    ({ kind: "change", id: changeID, proposal: { revision, saved, design } });
  const scope: WalkPosition = { kind: "scope" };
  const walkAddress = (walk: WalkPosition): WorkspaceAddress => ({ kind: "change", id: changeID, proposal: { revision, saved, walk } });
  const [flowListOpen, setFlowListOpen] = useState(false);
  const flowList = useRef<HTMLDivElement>(null);
  // Walk may list only changed flows. Match the names used by the full proposal.
  const qualifiers = flowTitleQualifiers(snapshot.flows, (item) => item.key);
  const flowName = (item: StudioFlow) => {
    const qualifier = qualifiers.get(item);
    return qualifier === undefined ? item.title : `${item.title} · ${qualifier}`;
  };
  const flowIndex = position.kind === "flow" ? flows.findIndex((flow) => flow.key === position.flowKey) : -1;
  const flow = flows[flowIndex];
  const previousIndex = position.kind === "scope" ? flows.length - 1 : flowIndex - 1;
  const boundary = snapshot.design_docs.markdown_files["docs/design/boundary/report.md"];
  const index = snapshot.design_docs.markdown_files["docs/design/index.md"];
  const nextFlow = flow === undefined ? undefined : flows[flowIndex + 1];
  const prevFlow = previousIndex >= 0 ? flows[previousIndex] : undefined;
  const intermediateFlow = flow !== undefined && nextFlow !== undefined;
  const showsReviewLink = intermediateFlow && (agreementReview !== undefined || (agreementHasChoices && agreement !== undefined));
  const showsAgreementInBar = intermediateFlow && !showsReviewLink && agreement !== undefined;
  const showsAgreementAtEnd = flow !== undefined && nextFlow === undefined &&
    (agreementReview !== undefined || agreement !== undefined);
  const directFlows = flows.length <= 4;
  const { resolvingTarget, reportRevealUnavailable } = useDesignNoteReveal();
  const resolvingWalkKey = resolvingTarget !== null && resolvingTarget.changeID === changeID &&
    resolvingTarget.context.kind === "proposal_feedback" && resolvingTarget.context.revision === revision
    ? resolvingTarget.key : undefined;
  const walkCannotHost = resolvingWalkKey !== undefined && (saved === true || position.kind === "scope" || flow === undefined);
  useEffect(() => {
    if (walkCannotHost && resolvingWalkKey !== undefined) {
      reportRevealUnavailable(resolvingWalkKey, "That item isn’t editable in this view.");
    }
  }, [walkCannotHost, resolvingWalkKey, reportRevealUnavailable]);
  const goFromFlowList = (address: WorkspaceAddress) => {
    setFlowListOpen(false);
    onNavigate(address);
  };
  return (
    <WorkspaceStage layout="walk" view="walk"
      proposalReadingKey={workspaceURL({ kind: "change", id: changeID, proposal: { revision, walk: position } })}>
      <nav className="walk-bar" aria-label="Walk the design">
        <WorkspaceLink variant="quiet" address={overviewAddress} onNavigate={onNavigate}>
          {earlier ? "Earlier version · Go to latest" : "‹ Design"}
        </WorkspaceLink>
        {flows.length > 1 ? (
          <div className="walk-step-pills" role="group" aria-label="Flows">
            <Popover label={directFlows || flow === undefined ? "Flows" : `Flows · ${flowIndex + 1} of ${flows.length}`}
              open={flowListOpen} onOpenChange={setFlowListOpen} onOpenAutoFocus={(event) => {
                const current = flowList.current?.querySelector<HTMLAnchorElement>("[aria-current]");
                if (current === null || current === undefined) return;
                event.preventDefault();
                current.focus({ preventScroll: true });
                // The popover gains its scrollable height when it positions.
                window.requestAnimationFrame(() => {
                  if (document.activeElement === current) current.scrollIntoView({ block: "nearest", inline: "nearest" });
                });
              }}>
              <div ref={flowList} className="walk-flow-list">
                <Ledger label="Flows">
                  {flows.map((item, ordinal) => (
                    <LedgerRow key={item.key}>
                      <WorkspaceLink address={walkAddress(startFlow(item))} current={ordinal === flowIndex ? "step" : undefined}
                        onNavigate={goFromFlowList}>{ordinal + 1} · {flowName(item)}</WorkspaceLink>
                    </LedgerRow>
                  ))}
                </Ledger>
              </div>
            </Popover>
            {directFlows ? flows.map((item, ordinal) => (
              <WorkspaceLink key={item.key} address={walkAddress(startFlow(item))}
                label={`Flow ${ordinal + 1} · ${flowName(item)}`}
                current={ordinal === flowIndex ? "step" : undefined} onNavigate={onNavigate}>{ordinal + 1}</WorkspaceLink>
            )) : null}
          </div>
        ) : null}
        {showsAgreementInBar || showsReviewLink ? (
          <div className="walk-bar-end">
            {showsReviewLink ? (
              <WorkspaceLink variant="accent" address={walkAddress(scope)} onNavigate={onNavigate}>
                {agreementReview === undefined ? "Review choices" : "Review updated choices"}
              </WorkspaceLink>
            ) : agreement?.(false)}
          </div>
        ) : null}
      </nav>
      {reviewRecovery === undefined ? null : <p className="walk-status">{reviewRecovery}</p>}
      {snapshot.stale ? <p className="walk-status" role="status">Showing the last evaluated design.</p> : null}
      {position.kind !== "scope" || (agreementReview === undefined && agreement === undefined) ? null : (
        <div className="walk-agreement-review">{agreementReview ?? agreement?.(true)}</div>
      )}
      {position.kind === "scope" ? (
        <WalkReading boundary={boundary} index={index} snapshot={snapshot}
          address={designAddress} flowAddress={walkAddress} onNavigate={onNavigate}
          previous={prevFlow === undefined ? undefined : (
            <WorkspaceLink variant="quiet" address={walkAddress(startFlow(prevFlow))} label={`Previous flow · ${flowName(prevFlow)}`}
              onNavigate={onNavigate}>‹ Previous flow</WorkspaceLink>
          )}
        />
      ) : flow !== undefined ? (
        <WalkFlow flow={flow} name={flowName(flow)} position={position} snapshot={snapshot} disabled={disabled} note={note}
          resolvingKey={walkCannotHost ? undefined : resolvingWalkKey}
          agreementDescribesFlow={agreementDescribesFlow && (showsAgreementInBar || showsAgreementAtEnd)}
          designAddress={designAddress} onNavigate={onNavigate}
          onPosition={(walk) => onNavigate(walkAddress(walk))} feedback={feedback}
          navigation={<>
            {prevFlow === undefined && nextFlow === undefined ? null : (
              <nav className="walk-flow-nav" aria-label="Neighboring flows">
                {prevFlow === undefined ? <span /> : (
                  <div className="walk-nav-item">
                    <WorkspaceLink variant="quiet" address={walkAddress(startFlow(prevFlow))} label={`Previous flow · ${flowName(prevFlow)}`}
                      onNavigate={onNavigate}>‹ Previous flow</WorkspaceLink>
                    <small>{flowName(prevFlow)}</small>
                  </div>
                )}
                {nextFlow === undefined ? null : (
                  <div className="walk-nav-item" data-end="true">
                    <Button variant="primary" aria-label={`Next flow · ${flowName(nextFlow)}`}
                      onClick={() => onNavigate(walkAddress(startFlow(nextFlow)))}>
                      Next flow →
                    </Button>
                    <small>{flowName(nextFlow)}</small>
                  </div>
                )}
              </nav>
            )}
            {showsAgreementAtEnd ? agreementReview ?? agreement?.(true) : null}
            {boundary === undefined && index === undefined ? null : (
              <div className="workspace-actions">
                {boundary === undefined ? null : (
                  <WorkspaceLink variant="accent" address={walkAddress(scope)} proposalLink onNavigate={onNavigate}>
                    System boundary
                  </WorkspaceLink>
                )}
                {index === undefined ? null : (
                  <WorkspaceLink variant="accent" address={designAddress({ kind: "document" })} proposalLink onNavigate={onNavigate}>
                    Design doc
                  </WorkspaceLink>
                )}
              </div>
            )}
          </>} />
      ) : <p className="walk-status">This flow is unavailable in the selected proposal.</p>}
    </WorkspaceStage>
  );
}

// WalkReading serves saved scope bookmarks, including designs with just an index.
function WalkReading({ boundary, index, snapshot, address, flowAddress, onNavigate, previous }: {
  boundary?: string;
  index?: string;
  snapshot: StudioSnapshot;
  address: (position: DesignPosition) => WorkspaceAddress;
  flowAddress: (position: WalkPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  previous?: React.ReactNode;
}) {
  const indexReading = index === undefined ? undefined : (
    <section className="walk-architecture walk-doc-pane" aria-label="Design doc">
      <DesignMarkdown markdown={index} file="docs/design/index.md" snapshot={snapshot}
        address={address} flowAddress={flowAddress} onNavigate={onNavigate} />
      {boundary === undefined ? previous : null}
    </section>
  );
  if (boundary === undefined) return indexReading ?? (
    <section className="walk-story">
      <h1>Design documents</h1>
      <p>This revision has no System boundary or Design doc.</p>
      {previous}
    </section>
  );
  return (
    <SplitPane storageKey="highbay:walk-split" label="Resize System boundary and Design doc panes"
      primary={
        <section className="walk-story" aria-label="System boundary">
          <p>See which services own the work and what the system depends on.</p>
          <div className="surface-card walk-boundary-card">
            <DesignMarkdown markdown={boundary} file="docs/design/boundary/report.md" snapshot={snapshot}
              address={address} flowAddress={flowAddress} onNavigate={onNavigate} surface="card" />
          </div>
          {index === undefined ? null : (
            <WorkspaceLink variant="accent" address={address({ kind: "document" })} proposalLink onNavigate={onNavigate}>
              Design doc
            </WorkspaceLink>
          )}
          {previous}
        </section>
      }
      secondary={indexReading} />
  );
}

// WalkFlow presents the authored paths and highlights only the selected trace.
function WalkFlow({ flow, name, position, snapshot, disabled, navigation, note, resolvingKey, agreementDescribesFlow, designAddress, onNavigate, onPosition, feedback }: {
  flow: StudioFlow;
  name: string;
  position: Extract<WalkPosition, { kind: "flow" }>;
  snapshot: StudioSnapshot;
  disabled: boolean;
  navigation: React.ReactNode;
  note?: React.ReactNode;
  resolvingKey?: string;
  agreementDescribesFlow?: boolean;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onPosition: (position: WalkPosition) => void;
  feedback?: WalkFeedback;
}) {
  const { reportRevealUnavailable } = useDesignNoteReveal();
  const original = position.stepKey === undefined ? undefined :
    designPathForStep(flow, snapshot.trace_ticks, position.stepKey, position.path);
  const path = original?.path ?? designPath(flow, snapshot.trace_ticks, position.path);
  const architecture = snapshot.services_views[0];
  const sequenceAvailable = path?.viewKey !== undefined;
  const sequence = sequenceAvailable && (position.diagram !== "system" || architecture === undefined);
  const viewKey = sequence ? path?.viewKey : architecture?.view_key;
  const diagramChoice = useRef<HTMLButtonElement>(null);
  const originalStep = useRef<HTMLElement>(null);
  const setOriginalStep = (element: HTMLElement | null) => { originalStep.current = element; };
  const restoreDiagramFocus = useRef(false);
  useEffect(() => {
    if (position.focusTool === undefined) originalStep.current?.focus();
  }, [flow.key, position.stepKey, position.focusTool]);
  useEffect(() => {
    if (!restoreDiagramFocus.current) return;
    restoreDiagramFocus.current = false;
    diagramChoice.current?.focus({ preventScroll: true });
  }, [sequence]);

  const chooseDiagram = (diagram: "system" | "sequence") => {
    if (sequence === (diagram === "sequence")) return;
    restoreDiagramFocus.current = true;
    onPosition({ ...position, diagram });
  };
  const choose = (selection: typeof position.path) => onPosition({ ...position, path: selection, tick: undefined, stepKey: undefined });
  const activeTick = original?.tick ?? path?.ticks.find((tick) => tick.tick_index === position.tick);
  const shownTicks = activeTick === undefined ? path?.ticks : [
    original === undefined ? activeTick : { ...activeTick, steps: activeTick.steps.filter((step) => step.step_key === original.step.key) },
  ];
  const highlighted = shownTicks === undefined ? undefined : highlightedPath(flow, shownTicks);
  const standaloneBranches = flow.branches.filter((branch) =>
    (path?.branch === branch.label && path.example === undefined) ||
    !flow.examples.some((example) => example.branch_label === branch.label),
  );
  const selectedCue = activeTick?.steps.length === 1 ? activeTick.steps[0] : undefined;
  const selectedStep = original?.step ?? flow.steps.find((step) => step.key === selectedCue?.step_key);
  const row: CorrectionRow = selectedStep !== undefined ? {
    subject: selectedStep.summary || selectedStep.key, target: ["step", flow.key, selectedStep.key],
  } : path?.example !== undefined ? {
    subject: `${name} · ${path.example.title}`, target: ["example", flow.key, path.example.key],
  } : { subject: name, target: ["flow", flow.key] };
  const targetUnavailable = resolvingKey !== undefined && (path === undefined || feedback === undefined);
  useEffect(() => {
    if (targetUnavailable && resolvingKey !== undefined) {
      reportRevealUnavailable(resolvingKey, "That item isn’t editable in this view.");
    }
  }, [targetUnavailable, resolvingKey, reportRevealUnavailable]);
  const shownPath = path?.example !== undefined ? { kind: "example" as const, key: path.example.key }
    : path?.branch !== undefined ? { kind: "branch" as const, key: path.branch } : undefined;
  const branch = row.target[0] === "flow" && shownPath?.kind === "branch" ? formatBranchLabel(shownPath.key) : undefined;
  const feedbackPosition = { ...position, path: shownPath, stepKey: selectedStep?.key };
  const caseOptions = [
    ...(path?.hasMainTrace ? [{
      key: "__main__",
      label: "Main",
      selected: path.branch === undefined && path.example === undefined,
      onSelect: () => choose(undefined),
    }] : []),
    ...flow.examples.map((example) => ({
      key: "example:" + example.key,
      label: example.title,
      selected: path?.example?.key === example.key,
      onSelect: () => choose({ kind: "example", key: example.key }),
    })),
    ...standaloneBranches.map((branch) => ({
      key: "branch:" + branch.label,
      label: formatBranchLabel(branch.label),
      selected: path?.branch === branch.label && path.example === undefined,
      onSelect: () => choose({ kind: "branch", key: branch.label }),
    })),
  ];
  const storyPane = (
    <section className="walk-story" id="walk-steps" tabIndex={-1}>
      <div className="walk-story-head">
        <h1>{name}</h1>
        {flow.description === undefined ? null : <p>{flow.description}</p>}
      </div>
      {viewKey === undefined ? null : <a className="walk-pane-link" href="#walk-diagram">View diagram ↓</a>}
      {flow.examples.length > 0 || standaloneBranches.length > 0 ? (
        <div className="walk-paths">
          <span aria-hidden="true">Path</span>
          <PillSwitch label="Path through this flow" options={caseOptions} />
        </div>
      ) : null}
      {path === undefined ? <p>This case or branch is unavailable in the selected proposal.</p> : null}
      {path?.example === undefined ? null : (
        <div className="walk-case">
          <p><strong>Example:</strong> {path.example.input}</p>
          <p><strong>Should happen:</strong> {path.example.expect}</p>
        </div>
      )}
      {note}
      {path === undefined || selectedStep !== undefined ? null : feedback?.(row, feedbackPosition, branch)}
      {flow.complete || agreementDescribesFlow ? null : <p>Highbay won’t generate a test for this unfinished flow.</p>}
      {original === undefined || original.tick !== undefined ? null : (
        <div className="walk-status" ref={setOriginalStep} tabIndex={-1} data-requested-step={original.step.key}>
          <strong>{original.step.summary || original.step.key}</strong>
          <FlowActions snapshot={snapshot} flow={flow} step={original.step} address={designAddress} onNavigate={onNavigate}
            walk={position.path ?? true} focusedTool={position.focusTool} />
          {original.step.assumptions.map((assumption) => <p key={assumption} className="walk-assumed"><strong>Assumed:</strong> {assumption}</p>)}
          {feedback?.(row, feedbackPosition)}
        </div>
      )}
      {path === undefined ? null : path.ticks.length === 0 ?
        flow.complete ? <p>This path has no evaluated steps yet.</p> : null : (
        <ol className="walk-steps" role="list" aria-label="Flow steps">
          {path.ticks.map((tick, index) => (
            <li key={tick.tick_index} className="walk-tick" data-active={activeTick === tick || undefined}>
              <Button variant="step" aria-pressed={activeTick === tick}
                onClick={() => onPosition({ ...position, stepKey: undefined, tick: activeTick === tick ? undefined : tick.tick_index })}>
                {tick.tick_index + 1}{tick.steps.length > 1 ? " · In parallel" : ""}
              </Button>
              <ul aria-label={tick.steps.length > 1 ? "Steps that run in parallel" : undefined}>
                {tick.steps.map((cue) => {
                  const step = flow.steps.find((item) => item.key === cue.step_key);
                  const area = snapshot.areas.find((item) => item.key === cue.area_key);
                  const exact = original !== undefined && tick === original.tick && cue.step_key === original.step.key;
                  return <li key={cue.step_key} ref={exact ? setOriginalStep : undefined} tabIndex={exact ? -1 : undefined}
                    aria-current={exact ? "step" : undefined} data-requested-step={exact ? cue.step_key : undefined}>
                    <strong>{step?.summary || cue.step_key}</strong>
                    <div className="walk-step-meta">
                      {step === undefined ? null : <FlowActions snapshot={snapshot} flow={flow} step={step}
                        address={designAddress} onNavigate={onNavigate} walk={position.path ?? true}
                        focusedTool={position.stepKey === step.key ? position.focusTool : undefined} />}
                      {area === undefined ? null : <span className="walk-tag">{area.title}</span>}
                      {step === undefined || step.after.length < 2 ? null : (
                        <span>{joinDescription(flow, step.after, path.ticks[index - 1])}</span>
                      )}
                      {cue.value_summary === undefined ? null : <span>{cue.value_summary}</span>}
                    </div>
                    {step?.assumptions.map((assumption) => <p key={assumption} className="walk-assumed"><strong>Assumed:</strong> {assumption}</p>)}
                    {selectedStep?.key === cue.step_key && tick === activeTick ? feedback?.(row, feedbackPosition) : null}
                    {feedback === undefined || disabled || tick !== activeTick || tick.steps.length < 2 || original !== undefined || step === undefined ? null : (
                      <LinkButton variant="text" aria-label={`Give feedback on ${step.summary || step.key}`}
                        onClick={() => onPosition({ ...feedbackPosition, tick: undefined, stepKey: step.key })}>Give feedback on this step</LinkButton>
                    )}
                  </li>;
                })}
              </ul>
            </li>
          ))}
        </ol>
      )}
      {navigation}
    </section>
  );
  if (viewKey === undefined) {
    return storyPane;
  }
  return (
    <SplitPane
      storageKey="highbay:walk-split"
      label="Resize flow steps and architecture panes"
      primary={storyPane}
      secondary={
        <section className="walk-architecture" aria-label={sequence ? "Sequence" : "Architecture"} id="walk-diagram" tabIndex={-1}>
          <div className="walk-diagram-body">
            <DesignDiagram scope={sequence ? name : "Architecture · Services"} snapshot={snapshot} viewKey={viewKey}
              address={designAddress} onNavigate={onNavigate}
              headerControls={<>
                {architecture === undefined || !sequenceAvailable ? null : (
                  <div className="walk-view-toggle" role="group" aria-label="Diagram presentation">
                    <Button ref={sequence ? undefined : diagramChoice} variant="ghost" aria-pressed={!sequence}
                      onClick={() => chooseDiagram("system")}>System diagram</Button>
                    <Button ref={sequence ? diagramChoice : undefined} variant="ghost" aria-pressed={sequence}
                      onClick={() => chooseDiagram("sequence")}>Sequence</Button>
                  </div>
                )}
                <a className="walk-pane-link" href="#walk-steps">↑ Back to steps</a>
              </>}
              presentation={sequence ? "sequence" : undefined} highlightedKeys={sequence ? undefined : highlighted} />
          </div>
        </section>
      }
    />
  );
}

// joinDescription names the steps that must finish before this one starts.
function joinDescription(flow: StudioFlow, dependencies: string[], previous: StudioSnapshot["trace_ticks"][number] | undefined): string {
  if (previous?.steps.length === dependencies.length && previous.steps.every((step) => dependencies.includes(step.step_key))) {
    return dependencies.length === 2 ? "After both preceding steps" : `After all ${dependencies.length} preceding steps`;
  }
  const names = dependencies.flatMap((key) => flow.steps.find((item) => item.key === key)?.summary ?? []);
  return "After " + new Intl.ListFormat("en", { type: "conjunction" }).format(names.map((name) => `“${name}”`));
}
