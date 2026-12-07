// Walk the evaluated design one flow at a time, including parallel steps and joins.
import React from "react";
import { designPath, highlightedPath, startFlow } from "../../domain/design-path";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import { Button, DesignDiagram, LinkButton, Textarea, WorkspaceLink, renderMessageMarkdown, type AgreedDiagramExport } from "../../ui";
import type { StudioFlowItem, StudioSnapshotResult } from "../../types";

interface WalkViewProps {
  changeID: string;
  revision: string;
  position: WalkPosition;
  flows: StudioFlowItem[];
  snapshot: StudioSnapshotResult;
  agreement: React.ReactNode;
  note?: React.ReactNode;
  disabled: boolean;
  exportAgreed: AgreedDiagramExport;
  onNavigate: (address: WorkspaceAddress) => void;
  onCorrect: (subject: string) => void;
}

// WalkView reads a saved proposal without recording a review or changing the design.
export function WalkView({ changeID, revision, position, flows, snapshot, agreement, note, disabled, exportAgreed, onNavigate, onCorrect }: WalkViewProps) {
  const proposal: WorkspaceAddress = { kind: "change", id: changeID, proposal: { revision } };
  const designAddress = (design: DesignPosition): WorkspaceAddress =>
    ({ kind: "change", id: changeID, proposal: { revision, design } });
  const scope: WalkPosition = { kind: "scope" };
  const walkAddress = (walk: WalkPosition): WorkspaceAddress => ({ kind: "change", id: changeID, proposal: { revision, walk } });
  const flowIndex = position.kind === "flow" ? flows.findIndex((flow) => flow.key === position.flowKey) : -1;
  const flow = flows[flowIndex];
  const previousIndex = position.kind === "scope" ? flows.length - 1 : flowIndex - 1;
  const boundary = snapshot.design_docs.markdown_files["docs/design/boundary/report.md"];
  const index = snapshot.design_docs.markdown_files["docs/design/index.md"];
  const hasScope = boundary !== undefined || index !== undefined;
  const next = flowIndex + 1 < flows.length ? startFlow(flows[flowIndex + 1]) : hasScope ? scope : undefined;
  return (
    <main className="walk-page" data-view="walk">
      <nav className="walk-bar" aria-label="Walk the design">
        <WorkspaceLink address={proposal} onNavigate={onNavigate}>‹ The proposal</WorkspaceLink>
        {flows.length > 1 ? flows.map((item, ordinal) => (
          <WorkspaceLink key={item.key} address={walkAddress(startFlow(item))} label={item.title}
            current={ordinal === flowIndex} onNavigate={onNavigate}>{ordinal + 1}</WorkspaceLink>
        )) : null}
        {hasScope ? <WorkspaceLink address={walkAddress(scope)} current={position.kind === "scope"}
          onNavigate={onNavigate}>Scope &amp; doc</WorkspaceLink> : null}
        {index === undefined ? null : <WorkspaceLink address={{ kind: "change", id: changeID, proposal: { revision, design: { kind: "document" } } }}
          onNavigate={onNavigate}>Design doc →</WorkspaceLink>}
        <div className="walk-agreement">{agreement}</div>
      </nav>
      {snapshot.stale ? <p className="walk-status" role="status">Showing the last evaluated design.</p> : null}
      {position.kind === "scope" ? (
        <div className="walk-reading">
          <section className="walk-story">
            <h1>Scope &amp; design doc</h1>
            {boundary === undefined ? hasScope ? null : <p>This proposal has no scope document.</p> : renderMessageMarkdown(boundary)}
            {previousIndex < 0 ? null : (
              <WorkspaceLink address={walkAddress(startFlow(flows[previousIndex]))} onNavigate={onNavigate}>‹ Previous flow</WorkspaceLink>
            )}
          </section>
          {index === undefined ? null : (
            <section className="walk-architecture" aria-label="Design doc">{renderMessageMarkdown(index)}</section>
          )}
        </div>
      ) : flow !== undefined ? (
        <WalkFlow flow={flow} position={position} snapshot={snapshot} disabled={disabled} note={note} exportAgreed={exportAgreed}
          designAddress={designAddress} onNavigate={onNavigate}
          onPosition={(walk) => onNavigate(walkAddress(walk))} onCorrect={onCorrect}
          navigation={previousIndex < 0 && next === undefined ? undefined : <nav className="walk-flow-nav" aria-label="Neighboring flows">
            {previousIndex < 0 ? <span /> : (
              <WorkspaceLink address={walkAddress(startFlow(flows[previousIndex]))} onNavigate={onNavigate}>‹ Previous flow</WorkspaceLink>
            )}
            {next === undefined ? null : <Button variant="primary" onClick={() => onNavigate(walkAddress(next))}>
              {next.kind === "scope" ? "Scope & doc" : "Next flow"} →
            </Button>}
          </nav>} />
      ) : <p className="walk-status">This flow is unavailable in the selected proposal.</p>}
    </main>
  );
}

// WalkFlow presents the authored paths and highlights only the selected trace.
function WalkFlow({ flow, position, snapshot, disabled, navigation, note, exportAgreed, designAddress, onNavigate, onPosition, onCorrect }: {
  flow: StudioFlowItem;
  position: Extract<WalkPosition, { kind: "flow" }>;
  snapshot: StudioSnapshotResult;
  disabled: boolean;
  exportAgreed: AgreedDiagramExport;
  navigation: React.ReactNode;
  note?: React.ReactNode;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onPosition: (position: WalkPosition) => void;
  onCorrect: (subject: string) => void;
}) {
  const path = designPath(flow, snapshot.trace_ticks, position.path);
  const architecture = snapshot.services_views[0];
  const sequenceAvailable = path?.viewKey !== undefined;
  const sequence = sequenceAvailable && (position.sequence === true || architecture === undefined);
  const viewKey = sequence ? path?.viewKey : architecture?.view_key;
  const choose = (selection: typeof position.path) => onPosition({ ...position, path: selection, tick: undefined });
  const activeTick = path?.ticks.find((tick) => tick.tick_index === position.tick);
  const highlighted = path === undefined ? undefined : highlightedPath(flow, activeTick === undefined ? path.ticks : [activeTick]);
  const standaloneBranches = flow.branches.filter((branch) => !flow.examples.some((example) => example.branch_label === branch.label));
  const mainPath = flow.examples.length > 0 && flow.examples.every((example) => example.branch_label !== undefined);
  const subject = [flow.title, path?.example?.title ?? path?.branch].filter(Boolean).join(" · ");
  return (
    <div className="walk-reading">
      <section className="walk-story" id="walk-steps" tabIndex={-1}>
        <h1>{flow.title}</h1>
        {flow.description === undefined ? null : <p>{flow.description}</p>}
        {viewKey === undefined ? null : <a className="walk-pane-link" href="#walk-diagram">View diagram ↓</a>}
        {flow.examples.length > 0 || standaloneBranches.length > 0 ? (
          <div className="walk-paths" role="group" aria-label="Cases and branches">
            {mainPath || flow.examples.length === 0 ? (
              <Button variant="ghost" aria-pressed={position.path === undefined} onClick={() => choose(undefined)}>Main path</Button>
            ) : null}
            {flow.examples.map((example) => (
              <Button key={example.key} variant="ghost" aria-pressed={path?.example?.key === example.key}
                onClick={() => choose({ kind: "example", key: example.key })}>{example.title}</Button>
            ))}
            {standaloneBranches.map((branch) => (
              <Button key={branch.label} variant="ghost" aria-pressed={position.path?.kind === "branch" && path?.branch === branch.label}
                onClick={() => choose({ kind: "branch", key: branch.label })}>{branch.label}</Button>
            ))}
          </div>
        ) : null}
        {path === undefined ? <p>This case or branch is unavailable in the selected proposal.</p> : null}
        {path?.example === undefined ? null : (
          <div className="walk-case">
            <p>{path.example.input}</p>
            <p><strong>{path.example.expect}</strong></p>
          </div>
        )}
        {path === undefined ? null : (
          <ol className="walk-steps" role="list" aria-label="Flow steps">
            {path.ticks.map((tick, index) => (
              <li key={tick.tick_index} className="walk-tick" data-active={activeTick === tick}>
                <Button variant="ghost" aria-pressed={activeTick === tick}
                  onClick={() => onPosition({ ...position, tick: activeTick === tick ? undefined : tick.tick_index })}>
                  {tick.tick_index + 1}{tick.steps.length > 1 ? " · In parallel" : ""}
                </Button>
                <ul aria-label={tick.steps.length > 1 ? "Steps that run in parallel" : undefined}>
                  {tick.steps.map((cue) => {
                    const step = flow.steps.find((item) => item.key === cue.step_key);
                    const area = snapshot.areas.find((item) => item.key === cue.area_key);
                    return <li key={cue.step_key}>
                      <strong>{step?.summary || cue.step_key}</strong>
                      {area === undefined ? null : <small>{area.title}</small>}
                      {step === undefined || step.after.length < 2 ? null : (
                        <p>{joinDescription(flow, step.after, path.ticks[index - 1])}</p>
                      )}
                      {cue.value_summary === undefined ? null : <p>{cue.value_summary}</p>}
                      {step?.assumptions.map((assumption) => <p key={assumption}><strong>Assumed</strong> · {assumption}</p>)}
                    </li>;
                  })}
                </ul>
              </li>
            ))}
          </ol>
        )}
        {note ?? (path === undefined ? null : <Button variant="secondary" disabled={disabled} onClick={() => onCorrect(subject)}>Change what happens</Button>)}
        {navigation}
      </section>
      <section className="walk-architecture" aria-label="Architecture" id="walk-diagram" tabIndex={-1}>
        {viewKey === undefined ? null : <>
          <a className="walk-pane-link" href="#walk-steps">↑ Back to steps</a>
          {architecture === undefined || !sequenceAvailable ? null : (
            <div className="walk-paths" role="group" aria-label="Diagram presentation">
              <Button variant="ghost" aria-pressed={!sequence} onClick={() => onPosition({ ...position, sequence: undefined })}>Architecture</Button>
              <Button variant="ghost" aria-pressed={sequence} onClick={() => onPosition({ ...position, sequence: true })}>Sequence</Button>
            </div>
          )}
          <DesignDiagram scope={sequence ? flow.title : "Whole system"} snapshot={snapshot} viewKey={viewKey}
            address={designAddress} onNavigate={onNavigate} exportAgreed={exportAgreed}
            arrangement={{ saved: snapshot.layout_json }}
            presentation={sequence ? "sequence" : undefined} highlightedKeys={sequence ? undefined : highlighted} dimUnhighlighted />
        </>}
      </section>
    </div>
  );
}

// WalkCorrection lets the reader send a case-specific correction without leaving the diagram.
export function WalkCorrection({ subject, words, saving, disabled, error, onWords, onCancel, onSend }: {
  subject: string;
  words: string;
  saving: boolean;
  disabled: boolean;
  error: string | null;
  onWords: (words: string) => void;
  onCancel: () => void;
  onSend: () => void;
}) {
  return <form className="walk-note" onSubmit={(event) => { event.preventDefault(); onSend(); }}>
    <label>What should happen instead?<small>{subject}</small>
      <Textarea value={words} rows={3} maxLength={3000} readOnly={saving} onChange={(event) => onWords(event.currentTarget.value)} />
    </label>
    {error === null ? null : <p role="alert">{error}</p>}
    <div className="workspace-actions">
      <Button variant="secondary" type="submit" disabled={disabled || saving || words.trim() === ""}>
        {saving ? "Sending…" : "Send to Architect"}
      </Button>
      <Button variant="ghost" disabled={saving} onClick={onCancel}>Cancel</Button>
    </div>
  </form>;
}

// SentWalkCorrection keeps the accepted words with their flow and case.
export function SentWalkCorrection({ words, onOpenChannel }: { words: string; onOpenChannel: () => void }) {
  return <div className="walk-note">
    <strong>Sent to Architect</strong>
    <p>{words}</p>
    <LinkButton variant="text" onClick={onOpenChannel}>Open Project channel</LinkButton>
  </div>;
}

// joinDescription names the steps that must finish before this one starts.
function joinDescription(flow: StudioFlowItem, dependencies: string[], previous: StudioSnapshotResult["trace_ticks"][number] | undefined): string {
  if (previous?.steps.length === dependencies.length && previous.steps.every((step) => dependencies.includes(step.step_key))) {
    return dependencies.length === 2 ? "After both preceding steps" : `After all ${dependencies.length} preceding steps`;
  }
  const names = dependencies.flatMap((key) => flow.steps.find((item) => item.key === key)?.summary ?? []);
  return "After " + new Intl.ListFormat("en", { type: "conjunction" }).format(names.map((name) => `“${name}”`));
}
