// The walk-ready proposal shows the decision and cases beside Architecture
// or the reading detail the person opened.
import React, { useState } from "react";
import {
  Button, DesignDiagram, FlowStepLane, Icon, Ledger, LedgerRow, LinkButton, PillSwitch, returningProposalLink, SplitPane, WorkspaceLink,
} from "../../ui";
import { designPath, diagramChanges, highlightedPath, startFlow } from "../../domain/design-path";
import type { CorrectionRow, CorrectionTarget } from "../../domain/corrections";
import { addressFromURL, type DesignPosition, type WalkPosition, type WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import type { StudioFlow, StudioSnapshot } from "../../types";

// ProposalPreview distinguishes which examples can become generated tests.
export function ProposalPreview({
  snapshot, flows, questionsToAnswer, disabled, walkAddress, readingKey, designAddress, onNavigate,
  qualifiers, isCorrectionOpen, onToggleCorrection, renderCorrectionBox,
  decision, metadata, boundary, architectWork, detailPane,
}: {
  decision: React.ReactNode;
  snapshot: StudioSnapshot;
  flows: StudioFlow[];
  questionsToAnswer: ReadonlySet<string>;
  disabled: boolean;
  walkAddress: (position: WalkPosition) => WorkspaceAddress;
  readingKey: string;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  qualifiers: ReadonlyMap<StudioFlow, string>;
  isCorrectionOpen: (target: CorrectionTarget) => boolean;
  onToggleCorrection: (row: CorrectionRow) => void;
  renderCorrectionBox: (target: CorrectionTarget) => React.ReactNode | undefined;
  metadata: readonly React.ReactNode[];
  boundary?: React.ReactNode;
  architectWork?: React.ReactNode;
  detailPane?: React.ReactNode;
}) {
  const [picked, setPicked] = useState<{ flowKey: string; exampleKey?: string } | undefined>(() => {
    const href = returningProposalLink(readingKey);
    if (href === undefined) return undefined;
    const destination = addressFromURL(new URL(href).search);
    const walk = destination.kind === "change" ? destination.proposal?.walk : undefined;
    if (walk?.kind !== "flow") return undefined;
    return { flowKey: walk.flowKey, exampleKey: walk.path?.kind === "example" ? walk.path.key : undefined };
  });
  const [showUnchanged, setShowUnchanged] = useState(false);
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
          <div className="proposal-decision">{decision}</div>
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
                const caseBox = renderCorrectionBox(row.target);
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
                      <LinkButton
                        variant="text"
                        aria-label={`Change what happens in ${row.subject}`}
                        aria-expanded={isCorrectionOpen(row.target)}
                        disabled={disabled}
                        onClick={() => onToggleCorrection(row)}
                      >
                        Change what happens
                      </LinkButton>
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
                  correction={{
                    label: "Correct " + row.subject,
                    expanded: isCorrectionOpen(row.target),
                    disabled,
                    onClick: () => onToggleCorrection(row),
                  }}
                  request={renderCorrectionBox(row.target)}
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
                  <LinkButton variant="text" onClick={() => onNavigate(designAddress({ kind: "architecture" }))}>Open architecture <Icon name="arrow" /></LinkButton>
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
                label: "Correct " + row.subject,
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
