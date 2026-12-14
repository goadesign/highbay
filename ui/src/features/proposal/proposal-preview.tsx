// The walk-ready proposal overview: cases to check and flow rows beside
// the architecture diagram, or beside the open reading detail in the
// secondary pane.
import React, { useState } from "react";
import {
  Button, DesignDiagram, FlowStepLane, Icon, Ledger, LedgerRow, LinkButton, PillSwitch, SplitPane, WorkspaceLink,
} from "../../ui";
import { designPath, diagramChanges, highlightedPath, startFlow } from "../../domain/design-path";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import type { StudioFlow, StudioSnapshot } from "../../types";

// ProposalPreview renders DDD's walk-ready split: cases to check and flow rows beside sticky C4 architecture.
export function ProposalPreview({
  snapshot, flows, questionsToAnswer, disabled, onWalk, designAddress, onNavigate,
  isSubjectOpen, onToggleCorrection, renderCorrectionBox,
  metadata, boundary, actions, architectWork, detailPane,
}: {
  snapshot: StudioSnapshot;
  flows: StudioFlow[];
  questionsToAnswer: ReadonlySet<string>;
  disabled: boolean;
  onWalk: (position: WalkPosition) => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  isSubjectOpen: (subject: string) => boolean;
  onToggleCorrection: (subject: string) => void;
  renderCorrectionBox: (subject: string) => React.ReactNode | undefined;
  metadata: readonly React.ReactNode[];
  boundary?: React.ReactNode;
  actions: React.ReactNode;
  architectWork?: React.ReactNode;
  detailPane?: React.ReactNode;
}) {
  const [picked, setPicked] = useState<{ flowKey: string; exampleKey?: string }>();
  const [showUnchanged, setShowUnchanged] = useState(false);
  const changed = new Set(flows.map(({ key }) => key));
  const unchanged = snapshot.flows.filter(({ key }) => !changed.has(key));
  const caseFlows = flows.filter((item) => item.examples.length > 0);
  const activeFlow = snapshot.flows.find((item) => item.key === picked?.flowKey) ?? caseFlows[0] ?? flows[0];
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
        {caseFlows.length === 0 ? null : (
          <section className="proposal-section" aria-label="Cases to check">
            <div className="walk-section-head">
              <h2>Cases to check</h2>
              <p>The Architect chose examples from the proposal where a branch or an assumption changes what happens.</p>
            </div>
            <div className="walk-cases-list">
              {caseFlows.map((item) => {
                const show = item.key === activeFlow?.key && activeExample !== undefined ? activeExample : item.examples[0];
                if (show === undefined) return null;
                const flowAssumptions = item.steps.flatMap((step) => step.assumptions);
                const caseSubject = `${item.title} · ${show.title}`;
                const caseBox = renderCorrectionBox(caseSubject);
                return (
                  <article key={item.key} className="walk-case-card" data-lit={item.key === activeFlow?.key || undefined}>
                    <div className="walk-case-head">
                      <h3>{item.title}</h3>
                      {item.examples.length > 1 ? (
                        <PillSwitch label={item.title} options={item.examples.map((entry) => ({
                          key: entry.key,
                          label: entry.title,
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
                      <LinkButton
                        variant="text"
                        aria-expanded={isSubjectOpen(caseSubject)}
                        disabled={disabled}
                        onClick={() => onToggleCorrection(caseSubject)}
                      >
                        Change what happens
                      </LinkButton>
                      <LinkButton variant="text" onClick={() => onWalk({ kind: "flow", flowKey: item.key, path: { kind: "example", key: show.key } })}>
                        Walk this flow <Icon name="arrow" />
                      </LinkButton>
                    </div>
                    {caseBox === undefined ? null : <div className="row-request-slot">{caseBox}</div>}
                  </article>
                );
              })}
            </div>
          </section>
        )}
        <section className="proposal-section" aria-label="Flows">
          <div className="walk-section-head">
            <h2>{snapshot.compared_with === "none" ? "Flows" : "Changed flows"} <small>{flows.length}</small></h2>
          </div>
          <div className="overview-lanes" aria-label="Flows">
            {flows.map((item) => (
              <FlowStepLane
                key={item.key}
                flow={item}
                snapshot={snapshot}
                openDecisionKeys={questionsToAnswer}
                heading={<LinkButton variant="text" onClick={() => onWalk(startFlow(item))}>{item.title}</LinkButton>}
                contractAddress={(serviceKey) => designAddress({ kind: "contracts", serviceKey })}
                correction={{
                  label: "Correct " + item.title,
                  expanded: isSubjectOpen(item.title),
                  disabled,
                  onClick: () => onToggleCorrection(item.title),
                }}
                request={renderCorrectionBox(item.title)}
                onNavigate={onNavigate}
              />
            ))}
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
                {unchanged.map(({ key, title }) => <LedgerRow key={key}>
                  <WorkspaceLink address={designAddress({ kind: "overview", flowKey: key })}
                    onNavigate={onNavigate}>{title}</WorkspaceLink>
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
        {actions}
          </div>
        }
        secondary={detailPane !== undefined ? <div className="dp-slot">{detailPane}</div> :
          previewViewKey === undefined && architectWork === undefined ? undefined : (
            <>
              {previewViewKey === undefined ? null : <aside className="overview-pane" aria-label="Architecture">
                <div className="overview-pane-head">
                  <h2>Architecture</h2>
                  <LinkButton variant="text" onClick={() => onNavigate(designAddress({ kind: "architecture" }))}>Open architecture <Icon name="arrow" /></LinkButton>
                </div>
                <DesignDiagram embedded scope={snapshot.proposal_view_key !== undefined ? "Design scope" : "Whole system"} snapshot={snapshot} viewKey={previewViewKey}
                  address={designAddress} onNavigate={onNavigate}
                  diffMarks={diagramChanges(snapshot)} highlightedKeys={activeFlow === undefined || path === undefined ? undefined : highlightedPath(activeFlow, path.ticks)}
                  dimUnhighlighted />
              </aside>}
              {architectWork}
            </>
          )
        }
      />
    </div>
  );
}

// ProposalFlow preserves the actual causal predecessors and authored branch labels.
export function ProposalFlow({ flow, disabled, isSubjectOpen, onToggleCorrection, renderCorrectionBox }: {
  flow: StudioFlow;
  disabled: boolean;
  isSubjectOpen: (subject: string) => boolean;
  onToggleCorrection: (subject: string) => void;
  renderCorrectionBox: (subject: string) => React.ReactNode | undefined;
}) {
  const stepNames = new Map(flow.steps.map((step) => [step.key, step.summary]));
  return (
    <>
      <Ledger label={flow.title}>
        {flow.steps.map((step, index) => (
          <LedgerRow
            key={step.key}
            index={index + 1}
            correction={{
              label: "Correct " + step.summary,
              expanded: isSubjectOpen(step.summary),
              disabled,
              onClick: () => onToggleCorrection(step.summary),
            }}
            request={renderCorrectionBox(step.summary)}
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
        ))}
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
