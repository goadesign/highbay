// FlowsView renders a searchable List-Detail flow index (matching Contracts)
// alongside one focused flow's steps, humanized branches, concrete examples,
// and a sequence diagram only when the flow spans multiple services or actors.
import React, { useMemo, useState } from "react";
import { designChecked, tabHasContent, uncheckedDesignText } from "../../domain/design-path";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import type { StudioFlow, StudioSnapshot, RevisionDecision } from "../../types";
import { Badge, DesignDiagram, FlowActions, FlowStepLane, Icon, Select, SplitPane, TextInput, WorkspaceLink } from "../../ui";
import { multiParticipantSequenceViews } from "./design-document";
import { UnusedFlowActions } from "./flow-tool-usage";

export interface FlowsViewProps {
  snapshot: StudioSnapshot;
  selectedFlowKey?: string;
  focusedAction?: { stepKey: string; tool: string };
  focusedUnusedTool?: string;
  subject?: { title: string; changeID: string; revision: string; saved?: true };
  openDecisionKeys?: ReadonlySet<string>;
  saved?: true;
  overviewViewKey?: string;
  address: (design: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}

export function FlowsView({
  snapshot,
  selectedFlowKey,
  focusedAction,
  focusedUnusedTool,
  subject,
  openDecisionKeys,
  saved,
  overviewViewKey,
  address,
  onNavigate,
}: FlowsViewProps) {
  const [search, setSearch] = useState("");
  const term = search.trim().toLowerCase();
  const qualifiers = useMemo(() => flowTitleQualifiers(snapshot.flows, (flow) => flow.key), [snapshot.flows]);
  const flowName = (flow: StudioFlow) => {
    const qualifier = qualifiers.get(flow);
    return qualifier === undefined ? flow.title : `${flow.title} · ${qualifier}`;
  };

  const areaByKey = useMemo(
    () => new Map(snapshot.areas.map((area) => [area.key, area])),
    [snapshot.areas],
  );
  const serviceByContainer = useMemo(() => {
    const map = new Map<string, StudioSnapshot["service_contracts"][number]>();
    for (const svc of snapshot.service_contracts) {
      if (svc.container_key !== undefined) map.set(svc.container_key, svc);
    }
    return map;
  }, [snapshot.service_contracts]);
  const openQuestionsByFlow = useMemo(() => {
    const byFlow = new Map<string, RevisionDecision[]>();
    for (const decision of snapshot.decisions) {
      if (decision.flow_key === undefined || !openDecisionKeys?.has(decision.key)) continue;
      const questions = byFlow.get(decision.flow_key);
      if (questions === undefined) byFlow.set(decision.flow_key, [decision]);
      else questions.push(decision);
    }
    return byFlow;
  }, [snapshot.decisions, openDecisionKeys]);
  const storyNames = useMemo(() => {
    const seen = new Set<string>();
    const list: string[] = [];
    for (const flow of snapshot.flows) {
      if (seen.has(flow.story)) continue;
      seen.add(flow.story);
      list.push(flow.story);
    }
    return list;
  }, [snapshot.flows]);
  const hasMultipleStories = storyNames.length > 1;
  const multiViews = useMemo(
    () => multiParticipantSequenceViews(snapshot.model_json),
    [snapshot.model_json],
  );

  const flowServices = (flow: StudioFlow) => {
    const seen = new Set<string>();
    const list: { key: string; title: string }[] = [];
    for (const step of flow.steps) {
      if (step.area_key === undefined) continue;
      const containerKey = areaByKey.get(step.area_key)?.container_key;
      if (containerKey === undefined) continue;
      const svc = serviceByContainer.get(containerKey);
      if (svc === undefined || seen.has(svc.service_key)) continue;
      seen.add(svc.service_key);
      list.push({ key: svc.service_key, title: svc.title });
    }
    return list;
  };

  const matchingFlows = useMemo(() => {
    if (term === "") return snapshot.flows;
    return snapshot.flows.filter((flow) => {
      if (flow.title.toLowerCase().includes(term)) return true;
      if (flow.story.toLowerCase().includes(term)) return true;
      if (qualifiers.get(flow)?.toLowerCase().includes(term)) return true;
      if (flow.description?.toLowerCase().includes(term)) return true;
      if (flow.steps.some((step) => step.summary.toLowerCase().includes(term))) return true;
      if (flow.branches.some((branch) => formatBranchLabel(branch.label).toLowerCase().includes(term))) return true;
      if (flow.examples.some((ex) => ex.title.toLowerCase().includes(term))) return true;
      const openQuestions = openQuestionsByFlow.get(flow.key) ?? [];
      if (openQuestions.length > 0 && ("question".includes(term) || openQuestions.some((q) => q.prompt.toLowerCase().includes(term)))) {
        return true;
      }
      return flowServices(flow).some(
        (svc) => svc.title.toLowerCase().includes(term) || svc.key.toLowerCase().includes(term),
      );
    });
  }, [snapshot.flows, term, qualifiers, areaByKey, serviceByContainer, openQuestionsByFlow]);

  const nothingMatched = term !== "" && matchingFlows.length === 0;
  // Keep the open flow pane stable even when a search query matches nothing.
  const activeFlow = selectedFlowKey === undefined
    ? snapshot.flows[0]
    : snapshot.flows.find((flow) => flow.key === selectedFlowKey);
  const activeServices = activeFlow === undefined ? [] : flowServices(activeFlow);
  const stepsByKey = useMemo(
    () => new Map((activeFlow?.steps ?? []).map((step) => [step.key, step])),
    [activeFlow],
  );

  const matchingGroups = useMemo(() => {
    if (!hasMultipleStories) return [{ story: "", flows: matchingFlows }];
    const byStory = new Map<string, StudioFlow[]>();
    const order: string[] = [];
    for (const flow of matchingFlows) {
      let list = byStory.get(flow.story);
      if (list === undefined) {
        list = [];
        byStory.set(flow.story, list);
        order.push(flow.story);
      }
      list.push(flow);
    }
    return order.map((story) => ({ story, flows: byStory.get(story) ?? [] }));
  }, [hasMultipleStories, matchingFlows]);

  const orderedMatchingFlows = hasMultipleStories
    ? matchingGroups.flatMap((group) => group.flows)
    : matchingFlows;
  const mobileFlowOptions = orderedMatchingFlows.map((flow) => {
    const openCount = openQuestionsByFlow.get(flow.key)?.length ?? 0;
    const name = hasMultipleStories && !qualifiers.has(flow) ? `${flow.story} · ${flow.title}` : flowName(flow);
    return {
      value: flow.key,
      label: openCount > 0
        ? `${name} · ${openCount} ${openCount === 1 ? "question" : "questions"}`
        : name,
    };
  });
  const activeQuestions = activeFlow === undefined ? [] : openQuestionsByFlow.get(activeFlow.key) ?? [];
  const selectedPickerValue = activeFlow !== undefined && matchingFlows.some((f) => f.key === activeFlow.key)
    ? activeFlow.key
    : "";
  const showSequence = activeFlow?.diagram_view_key !== undefined && multiViews.has(activeFlow.diagram_view_key);

  const contractAddress = (serviceKey: string) => address({ kind: "contracts", serviceKey });
  const questionAddress = subject === undefined || saved
    ? undefined
    : (decisionKey: string): WorkspaceAddress => ({
      kind: "change",
      id: subject.changeID,
      proposal: { revision: subject.revision, decision: decisionKey },
    });

  const renderFlowItem = (flow: StudioFlow) => {
    const services = flowServices(flow);
    const openCount = openQuestionsByFlow.get(flow.key)?.length ?? 0;
    const metaParts = [
      ...services.map((svc) => svc.title),
      ...(flow.branches.length > 0
        ? [`${flow.branches.length} ${flow.branches.length === 1 ? "branch" : "branches"}`]
        : []),
    ];
    return (
      <li key={flow.key} className="fl-item" data-has-questions={openCount > 0 || undefined}>
        <WorkspaceLink
          address={address({ kind: "overview", flowKey: flow.key })}
          current={activeFlow?.key === flow.key}
          onNavigate={onNavigate}
        >
          <span className="fl-item-row">
            <span className="fl-item-title">{flowName(flow)}</span>
            {openCount === 0 ? null : (
              <Badge variant="accent">{openCount === 1 ? "1 question" : `${openCount} questions`}</Badge>
            )}
          </span>
          {metaParts.length === 0 ? null : (
            <span className="fl-item-meta">{metaParts.join(" · ")}</span>
          )}
        </WorkspaceLink>
      </li>
    );
  };

  if (!tabHasContent(snapshot, "overview")) {
    return (
      <div className="fl-body">
        <p className="fl-none">{!designChecked(snapshot)
          ? uncheckedDesignText(snapshot, "Flows appear once Highbay has checked this design.")
          : "Flows describe how a request moves through your services. The Architect adds them when a change needs one."}</p>
        <UnusedFlowActions snapshot={snapshot} address={address} onNavigate={onNavigate} focusedTool={focusedUnusedTool} />
      </div>
    );
  }

  return (
    <div className="fl-body">
      <SplitPane
        storageKey="highbay:flows-split"
        layout="content"
        defaultRatio={0.28}
        minRatio={0.18}
        maxRatio={0.44}
        label="Resize flows list and detail panes"
        primary={
          <aside className="fl-rail" aria-label="Flows">
            <div className="fl-find-wrap">
              <TextInput
                type="search"
                aria-label="Search flows"
                placeholder="Filter flows…"
                value={search}
                autoCorrect="off"
                autoCapitalize="none"
                spellCheck={false}
                onChange={(event) => setSearch(event.currentTarget.value)}
                onKeyDown={(event) => {
                  if (event.key === "Escape" && search !== "") {
                    event.preventDefault();
                    setSearch("");
                  }
                }}
              />
            </div>
            <div className="fl-rail-head">
              <h2>Flows</h2>
              <span className="fl-rail-count">{matchingFlows.length}</span>
            </div>
            {nothingMatched ? <p className="fl-none">No matching flow.</p> : hasMultipleStories ? (
              <div className="fl-groups">
                {matchingGroups.map((group) => (
                  <section key={group.story} className="fl-group" aria-label={group.story}>
                    <h3 className="fl-group-head">{group.story}</h3>
                    <ul className="fl-list">{group.flows.map(renderFlowItem)}</ul>
                  </section>
                ))}
              </div>
            ) : (
              <ul className="fl-list">{matchingFlows.map(renderFlowItem)}</ul>
            )}
          </aside>
        }
        secondary={
          <section className="fl-pane" aria-label="Selected flow">
            {snapshot.flows.length > 0 ? (
              <div className="fl-pick">
                <label className="fl-pick-row">
                  Search flows
                  <TextInput
                    type="search"
                    placeholder="Find a flow, step, or service…"
                    value={search}
                    autoCorrect="off"
                    autoCapitalize="none"
                    spellCheck={false}
                    onChange={(event) => setSearch(event.currentTarget.value)}
                    onKeyDown={(event) => {
                      if (event.key === "Escape" && search !== "") {
                        event.preventDefault();
                        setSearch("");
                      }
                    }}
                  />
                </label>
                {nothingMatched ? <p className="fl-none">No matching flow.</p> : (
                  <label className="fl-pick-row">
                    Flow
                    <Select
                      aria-label="Flow"
                      value={selectedPickerValue}
                      options={selectedPickerValue !== "" ? mobileFlowOptions : [
                        { value: "", label: "Choose a flow", disabled: true },
                        ...mobileFlowOptions,
                      ]}
                      onValueChange={(nextKey) => {
                        if (nextKey !== "") onNavigate(address({ kind: "overview", flowKey: nextKey }));
                      }}
                    />
                  </label>
                )}
              </div>
            ) : null}

            {activeFlow === undefined ? (
              <p>This flow is unavailable in the selected design.</p>
            ) : (
              <div className="fl-detail">
                {hasMultipleStories && !qualifiers.has(activeFlow) ? (
                  <p className="fl-story">{activeFlow.story}</p>
                ) : null}
                <div className="fl-head" data-jump-highlight={activeFlow.key === selectedFlowKey || undefined}>
                  <h2>{flowName(activeFlow)}</h2>
                  <div className="fl-actions">
                    {subject === undefined ? null : (
                      <WorkspaceLink
                        variant="accent"
                        address={{
                          kind: "change",
                          id: subject.changeID,
                          proposal: {
                            revision: subject.revision,
                            saved,
                            walk: { kind: "flow", flowKey: activeFlow.key },
                          },
                        }}
                        onNavigate={onNavigate}
                      >
                        {activeFlow.complete ? "Open numbered trace" : "Walk this flow"} <Icon name="arrow" />
                      </WorkspaceLink>
                    )}
                    <WorkspaceLink
                      variant="quiet"
                      address={address({ kind: "architecture", viewKey: overviewViewKey, flowKey: activeFlow.key })}
                      onNavigate={onNavigate}
                    >
                      Inspect in Architecture <Icon name="arrow" />
                    </WorkspaceLink>
                  </div>
                </div>

                {activeFlow.complete ? null : (
                  <p className="fl-sum">Highbay won’t generate a test for this unfinished flow.</p>
                )}

                {activeServices.length > 0 || activeFlow.branches.length > 0 || activeFlow.examples.length > 0 || activeQuestions.length > 0 ? (
                  <div className="fl-meta">
                    {activeServices.length === 0 ? null : (
                      <span className="fl-meta-services">
                        {activeServices.map((svc) => (
                          <span key={svc.key} className="overview-tag">
                            <WorkspaceLink address={contractAddress(svc.key)} onNavigate={onNavigate}>
                              {svc.title}
                            </WorkspaceLink>
                          </span>
                        ))}
                      </span>
                    )}
                    {activeQuestions.length === 0 ? null : questionAddress === undefined ? (
                      <Badge variant="accent">
                        {activeQuestions.length === 1 ? "1 open question" : `${activeQuestions.length} open questions`}
                      </Badge>
                    ) : (
                      <WorkspaceLink address={questionAddress(activeQuestions[0].key)} onNavigate={onNavigate}>
                        <Badge variant="accent">
                          {activeQuestions.length === 1 ? "1 open question" : `${activeQuestions.length} open questions`}
                        </Badge>
                      </WorkspaceLink>
                    )}
                    {activeFlow.branches.length > 0 ? (
                      <span>{activeFlow.branches.length} {activeFlow.branches.length === 1 ? "branch" : "branches"}</span>
                    ) : null}
                    {activeFlow.examples.length > 0 ? (
                      <span>{activeFlow.examples.length} {activeFlow.examples.length === 1 ? "example" : "examples"}</span>
                    ) : null}
                  </div>
                ) : null}

                {activeFlow.description === undefined ? null : (
                  <p className="fl-sum">{activeFlow.description}</p>
                )}

                <section className="fl-sec" aria-label="Main path">
                  <FlowStepLane
                    flow={activeFlow}
                    snapshot={snapshot}
                    heading="Main path"
                    showSummary={false}
                    openDecisionKeys={openDecisionKeys}
                    contractAddress={contractAddress}
                    designAddress={address}
                    focusedAction={focusedAction}
                    questionAddress={questionAddress}
                    onNavigate={onNavigate}
                  />
                </section>

                {showSequence && activeFlow.diagram_view_key !== undefined ? (
                  <section className="fl-sec" aria-label="Sequence diagram">
                    <h3>Sequence</h3>
                    <DesignDiagram
                      embedded
                      scope={activeFlow.title}
                      snapshot={snapshot}
                      viewKey={activeFlow.diagram_view_key}
                      presentation="sequence"
                      address={address}
                      onNavigate={onNavigate}
                    />
                  </section>
                ) : null}

                {activeFlow.branches.length > 0 ? (
                  <section className="fl-sec" aria-label="Branches">
                    <h3>Branches</h3>
                    <ul className="fl-cards">
                      {activeFlow.branches.map((branch) => {
                        const branchTitle = formatBranchLabel(branch.label);
                        const branchSteps = branch.step_keys.flatMap((key) => {
                          const step = stepsByKey.get(key);
                          return step === undefined ? [] : [step];
                        });
                        const showBranchDiagram =
                          branch.diagram_view_key !== undefined && multiViews.has(branch.diagram_view_key);
                        return (
                          <li key={branch.label} className="fl-card">
                            <h4>{branchTitle}</h4>
                            {branchSteps.length > 0 ? (
                              <ol className="fl-branch-steps">
                                {branchSteps.map((step) => {
                                  const containerKey = step.area_key === undefined
                                    ? undefined
                                    : areaByKey.get(step.area_key)?.container_key;
                                  const svc = containerKey === undefined ? undefined : serviceByContainer.get(containerKey);
                                  return (
                                    <li key={step.key}>
                                      <span>{step.summary}</span>
                                      <FlowActions snapshot={snapshot} flow={activeFlow} step={step} address={address} onNavigate={onNavigate}
                                        focusedTool={focusedAction?.stepKey === step.key ? focusedAction.tool : undefined} />
                                      {svc === undefined ? null : (
                                        <span className="overview-tag">
                                          <WorkspaceLink address={contractAddress(svc.service_key)} onNavigate={onNavigate}>
                                            {svc.title}
                                          </WorkspaceLink>
                                        </span>
                                      )}
                                    </li>
                                  );
                                })}
                              </ol>
                            ) : null}
                            {showBranchDiagram && branch.diagram_view_key !== undefined ? (
                              <DesignDiagram
                                embedded
                                scope={`${activeFlow.title} · ${branchTitle}`}
                                snapshot={snapshot}
                                viewKey={branch.diagram_view_key}
                                presentation="sequence"
                                address={address}
                                onNavigate={onNavigate}
                              />
                            ) : null}
                          </li>
                        );
                      })}
                    </ul>
                  </section>
                ) : null}

                {activeFlow.examples.length > 0 ? (
                  <section className="fl-sec" aria-label="Examples">
                    <h3>Examples</h3>
                    <dl className="fl-examples">
                      {activeFlow.examples.map((example) => (
                        <div key={example.key} className="fl-example">
                          <dt>
                            <span>{example.title}</span>
                            {example.branch_label === undefined ? null : (
                              <Badge>{formatBranchLabel(example.branch_label)}</Badge>
                            )}
                          </dt>
                          <dd><span className="fl-ex-label">Input</span> {example.input}</dd>
                          <dd><span className="fl-ex-label">Expected outcome</span> {example.expect}</dd>
                        </div>
                      ))}
                    </dl>
                  </section>
                ) : null}
              </div>
            )}
            <UnusedFlowActions snapshot={snapshot} address={address} onNavigate={onNavigate}
              flowKey={activeFlow?.key} focusedTool={focusedUnusedTool} />
          </section>
        }
      />
    </div>
  );
}
