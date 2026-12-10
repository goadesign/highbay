// The Build view renders a fixed-geometry List-Detail workspace for the active build:
// a stable left stage list (Prepare, Services, Acceptance tests, Verify) paired with a
// calm right detail pane that preserves checklists across turn pauses, keeps failed
// verification reasons visible through repair, and shows an in-place completion hero.
import React, { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { WorkspaceAddress } from "../../domain/journey";
import { hasLiveManagedWork, roleHasLiveWork } from "../../domain/roles";
import type {
  AutoVerifyFailure, BuildTargetProgress, BuildVerificationProgress, BuildWorkerBlocker,
  TeamMessage, TeamRoleState,
} from "../../types";
import {
  BuildDetailPane, BuildStatusMark, type BuildDetailRecovery, type BuildServiceDetailRow, type BuildWorkerAttentionNotice,
} from "./build-detail";
import {
  buildVerifySummary, defaultSelectedBuildRow,
  type BuildRowStatus, type BuildSetupStepRow, type BuildStageListItem, type BuildTesterStatus,
} from "./build-model";
import {
  Alert, Badge, Button, DropdownItem, DropdownMenu, Icon, LiveTeamCard, ModalDialog,
  StageLead, StageRail, WorkspaceLink, WorkspaceStage,
  renderMessageMarkdown, resolveScopedRoleLiveWork, roleMatchesChangeScope, summarizeWorkingRoles, useCalmNow,
} from "../../ui";

// An agreement row links to what the person agreed to and can offer an action for that exact row.
export interface BuildAgreementRow {
  id: string;
  title: string;
  address: WorkspaceAddress;
  detail?: string;
  setAside?: () => void;
  restore?: () => void;
}

// The confirmation retains the exact action and consequence shown when the menu opened.
export interface SetAsideSelection {
  title: string;
  endsBuild: boolean;
  hasDependentChanges: boolean;
  confirm: () => void;
}

// A service row displays its latest observed progress, pinned slice owner, and any active blocker.
export type BuildServiceRow = BuildServiceDetailRow;

// A recovery points to the action available for the observed failure.
type BuildRecovery = BuildDetailRecovery;

// BuildRebuild names the saved branch or commit the server will rebuild from.
interface BuildRebuild {
  source: string;
  start: () => void;
}

// BuildRunControls names the active build and presents the actions it can accept.
interface BuildRunControls {
  title: string;
  pause?: () => void;
  resume?: () => void;
  attachedWorkers: readonly string[];
  rebuild?: BuildRebuild;
}

// PausableBuild ties the confirmation to the build named in the workspace bar.
export interface PausableBuild {
  title: string;
  pause: () => void;
}

// WorkerAttentionPrompt surfaces one managed or attached worker waiting on human input in its terminal.
export type WorkerAttentionPrompt = BuildWorkerAttentionNotice;

interface BuildViewProps {
  targetID?: string;
  heading: string;
  phase?: BuildTargetProgress["phase"];
  paused?: boolean;
  preparationSteps?: readonly BuildSetupStepRow[];
  loadingSlices?: boolean;
  services: readonly BuildServiceRow[];
  testerStatus?: BuildTesterStatus;
  testerRole?: TeamRoleState;
  testerBlocker?: BuildWorkerBlocker;
  verification?: BuildVerificationProgress;
  autoVerifyFailure?: AutoVerifyFailure;
  attentionPrompts?: readonly WorkerAttentionPrompt[];
  workChangeIDs?: ReadonlySet<string>;
  included: readonly BuildAgreementRow[];
  waiting: readonly BuildAgreementRow[];
  proposals: readonly { id: string; title: string; address: WorkspaceAddress; replacement: boolean }[];
  onNavigate: (address: WorkspaceAddress) => void;
  offline?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  flowLabels?: ReadonlyMap<string, string>;
  flowServices?: ReadonlyMap<string, ReadonlySet<string>>;
  singleServiceKey?: string;
  onFocusAgent?: (role: TeamRoleState) => void;
  onOpenTerminal?: (role: TeamRoleState) => void;
  onVerifyNow?: () => void;
  verdict?: WorkspaceAddress;
  onAddWaiting?: () => void;
  agreedDesign?: React.ReactNode;
  testFeedback?: React.ReactNode;
  notice?: string;
  recovery?: BuildRecovery;
  controls?: BuildRunControls;
  busy: boolean;
}

// BuildStartRefused keeps the saved design within reach when no build was accepted.
export function BuildStartRefused({ reason, busy, agreedDesign, onRetry, onAskArchitect }: {
  reason: string;
  busy: boolean;
  agreedDesign: React.ReactNode;
  onRetry: () => void;
  onAskArchitect: () => void;
}) {
  return (
    <WorkspaceStage layout="split" view="build-start-refused">
      <StageLead>
        <h1>The build could not start</h1>
        <Alert variant="warning" role="alert"><p>{reason}</p></Alert>
        <p className="stage-subtitle">Your agreement is saved.</p>
        <div className="workspace-actions">
          <Button variant="primary" disabled={busy} onClick={onRetry}>Retry build now</Button>
          <Button variant="ghost" onClick={onAskArchitect}>Ask Architect</Button>
        </div>
      </StageLead>
      <StageRail title="Agreed design" label="Agreed design">
        <div className="build-membership">{agreedDesign}</div>
      </StageRail>
    </WorkspaceStage>
  );
}

// BuildTestFindings presents the problems Highbay found in the build's submitted tests.
export function BuildTestFindings({ findings, error, busy, onRetry, onMessageTester }: {
  findings: readonly string[];
  error?: string;
  busy: boolean;
  onRetry: () => void;
  onMessageTester?: () => void;
}) {
  return <section className="build-test-findings" aria-label="Test findings">
    <h3>Test check findings</h3>
    {error === undefined ? <ul>{findings.map((finding, index) => <li key={index}>{renderMessageMarkdown(finding, { softBreak: "space" })}</li>)}</ul> : <>
      <p role="alert">{error}</p>
      <Button variant="secondary" disabled={busy} onClick={onRetry}>Retry reading test findings</Button>
    </>}
    {onMessageTester === undefined ? null : (
      <div className="workspace-actions">
        <Button variant="secondary" disabled={busy} onClick={onMessageTester}>Message Tester</Button>
      </div>
    )}
  </section>;
}

// AgreedBuildDesign opens flows and notes at the exact design the build implements,
// grouping by Story when multiple Stories are present and collapsing long flow lists.
export function AgreedBuildDesign({ flows, walk, document, onNavigate }: {
  flows: readonly { id: string; story?: string; title: string; address: WorkspaceAddress }[];
  walk: WorkspaceAddress;
  document: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const limit = 5;
  const visibleFlows = expanded || flows.length <= limit ? flows : flows.slice(0, limit);
  const storySet = new Set(flows.map((flow) => flow.story).filter((story): story is string => story !== undefined && story !== ""));
  const groupByStory = storySet.size > 1;
  const storyGroups: { story: string; items: typeof visibleFlows }[] = [];
  if (groupByStory) {
    const byStory = new Map<string, (typeof visibleFlows)[number][]>();
    for (const flow of visibleFlows) {
      const key = flow.story ?? "";
      let list = byStory.get(key);
      if (list === undefined) {
        list = [];
        byStory.set(key, list);
        storyGroups.push({ story: key, items: list });
      }
      list.push(flow);
    }
  }
  return <div className="agreed-design-rail">
    {visibleFlows.length === 0 ? null : groupByStory ? (
      <div className="agreed-flow-groups" aria-label="Agreed flows">
        {storyGroups.map((group) => (
          <div key={group.story} className="agreed-flow-group">
            {group.story === "" ? null : <p className="agreed-flow-story">{group.story}</p>}
            <ul className="agreed-flow-list">
              {group.items.map(({ id, title, address }) => <li key={id}>
                <WorkspaceLink variant="quiet" address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>
              </li>)}
            </ul>
          </div>
        ))}
      </div>
    ) : (
      <ul className="agreed-flow-list" aria-label="Agreed flows">{visibleFlows.map(({ id, title, address }) => <li key={id}>
        <WorkspaceLink variant="quiet" address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>
      </li>)}</ul>
    )}
    {flows.length > limit ? (
      <Button variant="ghost" onClick={() => setExpanded(!expanded)}>
        {expanded ? "Show fewer flows" : `Show all ${flows.length} flows`}
      </Button>
    ) : null}
    <div className="agreed-design-links">
      <WorkspaceLink variant="accent" address={walk} onNavigate={onNavigate}>Walk the agreed design <Icon name="arrow" /></WorkspaceLink>
      <WorkspaceLink variant="quiet" address={document} onNavigate={onNavigate}>Read design doc <Icon name="arrow" /></WorkspaceLink>
    </div>
  </div>;
}

// BuildChannelActivity composes LiveTeamCard for non-Build stages (such as Discover/Request)
// that show a concise channel heartbeat below their main composer.
export function BuildChannelActivity({
  messages, roles, omitHeartbeatHandles, offline = false, serviceTitles, singleServiceKey, agentsChannelOpen = false,
  visibleTerminalHandle, onOpenChannel, onFocusAgent, onToggleTerminal, onReplyMessage,
}: {
  messages: readonly TeamMessage[];
  roles: readonly TeamRoleState[];
  omitHeartbeatHandles?: ReadonlySet<string>;
  offline?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  agentsChannelOpen?: boolean;
  onOpenChannel: () => void;
  onFocusAgent?: (role: TeamRoleState, messageID?: string) => void;
  visibleTerminalHandle?: string;
  onToggleTerminal: (role: TeamRoleState, trigger: HTMLButtonElement) => void;
  onReplyMessage?: (message: TeamMessage) => void;
}) {
  const heartbeatRoles = omitHeartbeatHandles === undefined || omitHeartbeatHandles.size === 0
    ? roles
    : roles.filter((role) => !omitHeartbeatHandles.has(role.handle));
  const working = summarizeWorkingRoles(heartbeatRoles, serviceTitles, singleServiceKey);
  return (
    <LiveTeamCard
      label="Project channel activity"
      messages={agentsChannelOpen ? [] : messages}
      roles={roles}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      heartbeatActive={working !== undefined}
      heartbeat={working === undefined ? undefined : <span>{working}</span>}
      heartbeatPulse={!offline && hasLiveManagedWork(heartbeatRoles)}
      actionLabel="Open Project channel"
      onOpenChannel={onOpenChannel}
      onFocusAgent={onFocusAgent}
      visibleTerminalHandle={visibleTerminalHandle}
      onToggleTerminal={onToggleTerminal}
      onReplyMessage={onReplyMessage}
    />
  );
}

interface ProjectBuildBandProps {
  current?: { address: WorkspaceAddress; verdict?: WorkspaceAddress; progress?: string; agreements: readonly BuildAgreementRow[] };
  waiting: readonly BuildAgreementRow[];
  preparing: readonly BuildAgreementRow[];
  onNavigate: (address: WorkspaceAddress) => void;
  busy?: boolean;
  onStart?: () => void;
}

// ProjectBuildBand groups the active build and agreements by their observed relation to it.
export function ProjectBuildBand({ current, waiting, preparing, onNavigate, busy = false, onStart }: ProjectBuildBandProps) {
  const [changeToSetAside, setChangeToSetAside] = useState<SetAsideSelection>();
  const groups = [
    { title: "Agreed for the next build", agreements: waiting, start: onStart },
    { title: "Preparing the next build", agreements: preparing },
  ];
  return <>
    {current === undefined ? null : <section className="project-band" aria-label="In the build">
      <div className="workspace-actions project-build-heading">
        <h2>In the build</h2>
        <div className="workspace-actions">
          <WorkspaceLink variant="quiet" address={current.address} onNavigate={onNavigate}>Open build <Icon name="chevron" /></WorkspaceLink>
          {current.verdict === undefined ? null : <WorkspaceLink variant="accent" address={current.verdict} onNavigate={onNavigate}>Review result</WorkspaceLink>}
        </div>
      </div>
      <div className="project-build-card">
        {current.progress === undefined ? null : <p className="project-build-progress">{current.progress}</p>}
        <ProjectAgreementList label="Active agreements" agreements={current.agreements} onNavigate={onNavigate}
          onSetAside={busy ? undefined : setChangeToSetAside} />
      </div>
    </section>}
    {groups.map(({ title, agreements, start }) => agreements.length === 0 ? null : (
      <section key={title} className="project-band" aria-label={title}>
        <h2>{title}</h2>
        <ProjectAgreementList label={title} agreements={agreements} onNavigate={onNavigate} />
        {start === undefined ? null : <Button variant="primary" onClick={start} disabled={busy}>Start build</Button>}
      </section>
    ))}
    <SetAsideDialog selection={changeToSetAside} busy={busy} onClose={() => setChangeToSetAside(undefined)} />
  </>;
}

// ProjectSetAside keeps the names and resume actions available below merged agreements.
export function ProjectSetAside({ agreements, onNavigate, busy }: {
  agreements: readonly BuildAgreementRow[];
  onNavigate: (address: WorkspaceAddress) => void;
  busy: boolean;
}) {
  const [open, setOpen] = useState(false);
  if (agreements.length === 0) return null;
  return <section className="project-band" aria-label="Set aside">
    <Button variant="ghost" aria-expanded={open} aria-controls="project-set-aside" onClick={() => setOpen(!open)}>
      Set aside ({agreements.length})
    </Button>
    <ul id="project-set-aside" className="workspace-rows" hidden={!open}>
      {agreements.map((item) => <li key={item.id} className="project-build-agreement">
        <WorkspaceLink address={item.address} onNavigate={onNavigate}><strong>{item.title}</strong></WorkspaceLink>
        {item.restore === undefined ? null : <Button variant="ghost" disabled={busy} onClick={item.restore}
          aria-label={`Resume ${item.title}`}>Resume</Button>}
      </li>)}
    </ul>
  </section>;
}

// PauseBuildDialog keeps the same confirmation available from every workspace view.
export function PauseBuildDialog({ build, busy, onClose }: {
  build: PausableBuild | undefined;
  busy: boolean;
  onClose: () => void;
}) {
  return <ModalDialog id="pause-build" open={build !== undefined} title="Pause the active build?" onClose={onClose}
    footer={<div className="build-confirm-actions">
      <Button variant="primary" onClick={onClose}>Keep building</Button>
      <Button variant="secondary" disabled={busy} onClick={() => {
        onClose();
        build?.pause();
      }}>Pause build</Button>
    </div>}>
    {build === undefined ? null : <>
      <strong>{build.title}</strong>
      <p>Pauses work on this build. Checked services, working copies, commits, and your agreement are kept. Drafting and reviewing proposals continue.</p>
    </>}
  </ModalDialog>;
}

// BuildView renders the fixed-geometry List-Detail Build workspace.
export function BuildView({
  targetID, heading, phase = "implementing", paused = false, preparationSteps = [], loadingSlices = false,
  services, testerStatus, testerRole, testerBlocker, verification, autoVerifyFailure,
  attentionPrompts = [], workChangeIDs, included, waiting, proposals, onNavigate,
  offline = false, serviceTitles, flowLabels, flowServices, singleServiceKey, onFocusAgent, onOpenTerminal,
  onVerifyNow, verdict, onAddWaiting, agreedDesign, testFeedback,
  notice, recovery, controls, busy,
}: BuildViewProps) {
  const [changeToSetAside, setChangeToSetAside] = useState<SetAsideSelection>();
  const [buildToRebuild, setBuildToRebuild] = useState<BuildRebuild & { title: string }>();
  const [manualSelection, setManualSelection] = useState<{ targetID?: string; key: string } | null>(null);
  const [focusPinned, setFocusPinned] = useState<{ targetID?: string; key: string } | null>(null);
  const tabRefs = useRef<Record<string, HTMLButtonElement | null>>({});
  const detailRef = useRef<HTMLElement | null>(null);

  useEffect(() => {
    if (focusPinned === null || detailRef.current === null || typeof document === "undefined") return;
    if (!detailRef.current.contains(document.activeElement)) {
      setFocusPinned(null);
    }
  });

  const rebuild = controls?.rebuild === undefined ? undefined : { title: controls.title, ...controls.rebuild };
  const membershipTitle = included.length > 1 ? "In the build" : "What you agreed to";
  const nowMs = useCalmNow(!offline);
  const preparing = preparationSteps.length > 0;
  const setupStopped = phase === "setup_blocked";

  // Build fixed-height left-rail stage items in stable order:
  // Prepare (only while preparing/stopped) -> Services -> Acceptance tests -> Verify.
  const rows: BuildStageListItem[] = [];
  if (preparing || setupStopped) {
    const activeStep = preparationSteps.find((step) => step.status === "active");
    rows.push({
      key: "prepare",
      kind: "prepare",
      title: "Prepare",
      summary: setupStopped ? "Setup stopped" : activeStep?.label ?? "Preparing build",
      status: setupStopped ? "attention" : "active",
      pulse: !setupStopped && !paused && !offline,
      settled: false,
    });
  }
  for (const service of services) {
    const work = !service.checked && service.builder !== undefined
      ? resolveScopedRoleLiveWork(service.builder, undefined, workChangeIDs)
      : undefined;
    const isAttention = !paused && (service.blocker !== undefined || (!service.checked && (service.attention === true || service.conflicts.length > 0)));
    const isChecked = service.checked && !isAttention;
    const isActive = !isChecked && !isAttention && !paused && (service.active ?? true);
    const doneCount = work?.steps.filter((step) => step.status === "done").length ?? 0;
    const allStepsDone = !isChecked && work !== undefined && work.steps.length > 0 && doneCount === work.steps.length;
    const status: BuildRowStatus = isChecked ? "done" : isAttention ? "attention" : isActive ? "active" : "pending";
    const pulse = status === "active" && !allStepsDone && !offline && service.builder !== undefined &&
      service.builder.terminal_managed && roleMatchesChangeScope(service.builder, undefined, workChangeIDs) &&
      roleHasLiveWork(service.builder);
    const stepHint = !isChecked && work !== undefined && work.steps.length > 0
      ? `${doneCount} of ${work.steps.length} steps`
      : undefined;
    rows.push({
      key: `service:${service.id}`,
      kind: "service",
      title: service.title,
      summary: isChecked ? "Checked" : isAttention ? service.detail : stepHint ?? service.detail,
      status,
      pulse,
      settled: isChecked,
    });
  }
  if (!preparing && testerStatus !== undefined) {
    const work = !testerStatus.ready && testerRole !== undefined
      ? resolveScopedRoleLiveWork(testerRole, undefined, workChangeIDs)
      : undefined;
    const isAttention = !testerStatus.ready && (testerStatus.attention || testerBlocker !== undefined);
    const isActive = !testerStatus.ready && !isAttention && !paused && testerStatus.active;
    const doneCount = work?.steps.filter((step) => step.status === "done").length ?? 0;
    const allStepsDone = !testerStatus.ready && work !== undefined && work.steps.length > 0 && doneCount === work.steps.length;
    const status: BuildRowStatus = testerStatus.ready ? "done" : isAttention ? "attention" : isActive ? "active" : "pending";
    const pulse = status === "active" && !allStepsDone && !offline && (
      testerStatus.state === "reported" ||
      (testerRole !== undefined && testerRole.terminal_managed &&
        roleMatchesChangeScope(testerRole, undefined, workChangeIDs) && roleHasLiveWork(testerRole))
    );
    const stepHint = !testerStatus.ready && work !== undefined && work.steps.length > 0
      ? `${doneCount} of ${work.steps.length} steps`
      : undefined;
    rows.push({
      key: "tests",
      kind: "tests",
      title: "Acceptance tests",
      summary: testerStatus.ready ? "Tests accepted" : isAttention ? testerStatus.label : stepHint ?? testerStatus.label,
      status,
      pulse,
      settled: testerStatus.ready,
    });
  }
  const allReady = services.length > 0 && services.every((service) => service.checked) &&
    (testerStatus === undefined || testerStatus.ready);
  const deferVerifyForLoad = loadingSlices && verification === undefined && phase === "implementing";
  if (!preparing && !setupStopped && !deferVerifyForLoad) {
    const verifyMeta = buildVerifySummary(phase, verification, autoVerifyFailure, allReady, paused);
    rows.push({
      key: "verify",
      kind: "verify",
      title: "Verify",
      summary: verifyMeta.summary,
      status: verifyMeta.status,
      pulse: verifyMeta.pulse && !offline && !paused,
      settled: verifyMeta.settled,
    });
  }

  const stickyKey = manualSelection !== null && manualSelection.targetID === targetID ? manualSelection.key : undefined;
  const focusKey = focusPinned !== null && focusPinned.targetID === targetID ? focusPinned.key : undefined;
  const pinnedKey = stickyKey ?? focusKey;
  const activeKey = (pinnedKey !== undefined && rows.some((row) => row.key === pinnedKey))
    ? pinnedKey
    : defaultSelectedBuildRow(rows, phase);
  const selectedRow = rows.find((row) => row.key === activeKey) ?? rows[0];

  const onSelectRow = (key: string) => {
    setFocusPinned(null);
    setManualSelection({ targetID, key });
  };
  const onTabKeyDown = (event: React.KeyboardEvent<HTMLButtonElement>, index: number) => {
    if (rows.length <= 1) return;
    let nextIndex: number | undefined;
    if (event.key === "ArrowDown") nextIndex = (index + 1) % rows.length;
    else if (event.key === "ArrowUp") nextIndex = (index - 1 + rows.length) % rows.length;
    else if (event.key === "Home") nextIndex = 0;
    else if (event.key === "End") nextIndex = rows.length - 1;
    if (nextIndex === undefined) return;
    event.preventDefault();
    const targetRow = rows[nextIndex];
    onSelectRow(targetRow.key);
    tabRefs.current[targetRow.key]?.focus();
  };

  return <>
    <WorkspaceStage layout="wide" view="build">
      <header className="build-stage-header">
        <div className="build-stage-title">
          <h1>{heading}</h1>
          {paused && heading !== "Build paused" ? <Badge variant="default">Paused</Badge> : null}
        </div>
        <div className="build-stage-actions">
          {phase === "review_ready" && selectedRow?.kind !== "verify" && verdict !== undefined ? (
            <WorkspaceLink variant="primary" address={verdict} onNavigate={onNavigate}>
              Review verified build <Icon name="arrow" />
            </WorkspaceLink>
          ) : null}
          {controls?.pause === undefined ? null : (
            <Button variant="secondary" aria-label="Pause build" disabled={busy} onClick={controls.pause}>
              <Icon name="pause" /> Pause
            </Button>
          )}
          {rebuild === undefined || busy ? null : (
            <BuildActionMenu label="Build options" action="Rebuild from scratch" onSelect={() => setBuildToRebuild(rebuild)} />
          )}
        </div>
      </header>
      {notice !== undefined || controls?.resume !== undefined ? (
        <div className="build-alerts">
          {notice === undefined ? null : <Alert variant="warning" role="alert"><p>{notice}</p></Alert>}
          {controls?.resume === undefined ? null : (
            <div className="build-resume">
              {controls.attachedWorkers.length === 0 ? null : (
                <p>Still open in your terminals: {new Intl.ListFormat("en").format(controls.attachedWorkers)}</p>
              )}
              <Button variant={recovery === undefined ? "primary" : "secondary"} disabled={busy} onClick={controls.resume}>
                Resume build
              </Button>
            </div>
          )}
        </div>
      ) : null}
      <div className="build-workspace">
        <div className="build-sidebar">
          <ul className="build-list" role="tablist" aria-orientation="vertical" aria-label="Build stages">
            {rows.map((row, index) => {
              const selected = row.key === selectedRow?.key;
              return (
                <li key={row.key} role="presentation">
                  <Button
                    ref={(el) => { tabRefs.current[row.key] = el; }}
                    variant="step"
                    role="tab"
                    id={`build-tab-${row.key}`}
                    aria-selected={selected}
                    aria-controls="build-stage-detail"
                    tabIndex={selected ? 0 : -1}
                    data-status={row.status}
                    data-build-stage={row.kind}
                    data-checked={row.settled || undefined}
                    onClick={() => onSelectRow(row.key)}
                    onKeyDown={(event) => onTabKeyDown(event, index)}
                  >
                    <BuildStatusMark status={row.status} animated={row.pulse} />
                    <span className="build-list-copy">
                      <strong>{row.title}</strong>
                      <span>{row.summary}</span>
                    </span>
                  </Button>
                </li>
              );
            })}
          </ul>
          {proposals.length === 0 ? null : (
            <section className="build-waiting">
              <h2>Ready to review</h2>
              <ul>
                {proposals.map(({ id, title, address, replacement }) => <li className="workspace-actions" key={id}>
                  <span>{title}</span>
                  <WorkspaceLink variant="accent" address={address} onNavigate={onNavigate}
                    label={replacement ? `Read the update: ${title}` : `Review design: ${title}`}>
                    {replacement ? "Read the update" : "Review design"}
                  </WorkspaceLink>
                </li>)}
              </ul>
            </section>
          )}
          {waiting.length === 0 ? null : (
            <section className="build-waiting">
              <h2>Agreed for the next build</h2>
              <ul aria-label="Waiting agreements">
                {waiting.map((item) => <li key={item.id}>
                  <WorkspaceLink address={item.address} onNavigate={onNavigate}>{item.title}</WorkspaceLink>
                  {item.detail === undefined ? null : <small>{item.detail}</small>}
                </li>)}
              </ul>
              {onAddWaiting === undefined ? null : (
                <Button variant="secondary" disabled={busy} onClick={onAddWaiting}>Add to this build now</Button>
              )}
            </section>
          )}
          {included.length === 0 && agreedDesign === undefined ? null : (
            <section className="build-agreement-card" aria-label={membershipTitle}>
              <div className="build-agreement-head">
                <h2>{membershipTitle}</h2>
                {included.length === 1 && !busy ? (
                  <BuildChangeMenu item={included[0]} index={0} count={1} onSelect={setChangeToSetAside} />
                ) : null}
              </div>
              <div className="build-membership">
                {included.length === 0 ? null : <ul>
                  {included.map((item, index) => <li key={item.id}>
                    <div>
                      <WorkspaceLink address={item.address} onNavigate={onNavigate}>{item.title}</WorkspaceLink>
                      {item.detail === undefined ? null : <small>{item.detail}</small>}
                    </div>
                    {busy || included.length === 1 ? null : <BuildChangeMenu item={item} index={index} count={included.length} onSelect={setChangeToSetAside} />}
                  </li>)}
                </ul>}
                {included.length < 2 ? agreedDesign : null}
              </div>
            </section>
          )}
        </div>
        <section
          ref={detailRef}
          id="build-stage-detail"
          className="build-detail"
          role="tabpanel"
          aria-labelledby={selectedRow === undefined ? undefined : `build-tab-${selectedRow.key}`}
          data-build-row={selectedRow?.key}
          data-settled={selectedRow?.settled ? "true" : undefined}
          onFocusCapture={() => {
            if (selectedRow !== undefined) {
              setFocusPinned({ targetID, key: selectedRow.key });
            }
          }}
          onBlurCapture={(event) => {
            const next = event.relatedTarget;
            if (!(next instanceof Node) || !event.currentTarget.contains(next)) {
              setFocusPinned(null);
            }
          }}
        >
          <BuildDetailPane
            selectedRow={selectedRow}
            phase={phase}
            paused={paused}
            offline={offline}
            busy={busy}
            nowMs={nowMs}
            allReady={allReady}
            loadingSlices={loadingSlices}
            preparationSteps={preparationSteps}
            services={services}
            testerStatus={testerStatus}
            testerRole={testerRole}
            testerBlocker={testerBlocker}
            verification={verification}
            autoVerifyFailure={autoVerifyFailure}
            recovery={recovery}
            attentionPrompts={attentionPrompts}
            workChangeIDs={workChangeIDs}
            serviceTitles={serviceTitles}
            flowLabels={flowLabels}
            flowServices={flowServices}
            singleServiceKey={singleServiceKey}
            verdict={verdict}
            testFeedback={testFeedback}
            onNavigate={onNavigate}
            onFocusAgent={onFocusAgent}
            onOpenTerminal={onOpenTerminal}
            onVerifyNow={onVerifyNow}
          />
        </section>
      </div>
    </WorkspaceStage>
    <ModalDialog id="rebuild-from-scratch" open={buildToRebuild !== undefined} title="Rebuild from scratch?"
      onClose={() => setBuildToRebuild(undefined)}
      footer={<div className="build-confirm-actions">
        <Button variant="primary" onClick={() => setBuildToRebuild(undefined)}>Keep current build</Button>
        <Button variant="secondary" disabled={busy} onClick={() => {
          const start = buildToRebuild?.start;
          setBuildToRebuild(undefined);
          start?.();
        }}>Rebuild from scratch</Button>
      </div>}>
      {buildToRebuild === undefined ? null : <>
        <strong>{buildToRebuild.title}</strong>
        <p>Discards this build’s unmerged working copies and starts Builders, tests, and verification over from <code className="build-rebuild-source">{buildToRebuild.source}</code>. Your agreed proposal is kept.</p>
      </>}
    </ModalDialog>
    <SetAsideDialog selection={changeToSetAside} busy={busy} onClose={() => setChangeToSetAside(undefined)} />
  </>;
}

// ProjectAgreementList keeps each entry on its saved agreement address and omits empty lists.
function ProjectAgreementList({ label, agreements, onNavigate, onSetAside }: {
  label: string;
  agreements: readonly BuildAgreementRow[];
  onNavigate: (address: WorkspaceAddress) => void;
  onSetAside?: (selection: SetAsideSelection) => void;
}) {
  return agreements.length === 0 ? null : <ul className="workspace-rows" aria-label={label}>
    {agreements.map((item, index) => <li key={item.id} className="project-build-agreement">
      <WorkspaceLink address={item.address} onNavigate={onNavigate}>
        <strong>{item.title}</strong>
        {item.detail === undefined ? null : <span>{item.detail}</span>}
      </WorkspaceLink>
      {onSetAside === undefined ? null : <BuildChangeMenu item={item} index={index} count={agreements.length} onSelect={onSetAside} />}
    </li>)}
  </ul>;
}

// BuildChangeMenu opens a confirmation for the agreement and build shown on the row.
function BuildChangeMenu({ item, index, count, onSelect }: {
  item: BuildAgreementRow;
  index: number;
  count: number;
  onSelect: (selection: SetAsideSelection) => void;
}) {
  const confirm = item.setAside;
  return confirm === undefined ? null : <BuildActionMenu label={`Actions for ${item.title}`} action="Set aside"
    onSelect={() => onSelect({ title: item.title, endsBuild: index === 0, hasDependentChanges: index < count - 1, confirm })} />;
}

// BuildActionMenu waits for focus to return to the trigger before opening the confirmation.
function BuildActionMenu({ label, action, onSelect }: { label: string; action: string; onSelect: () => void }) {
  const pending = useRef<(() => void) | undefined>(undefined);
  return <DropdownMenu label={label} trigger={<Icon name="more" />}
    onClosed={() => {
      const selected = pending.current;
      pending.current = undefined;
      selected?.();
    }}>
    <DropdownItem onSelect={() => { pending.current = onSelect; }}>{action}</DropdownItem>
  </DropdownMenu>;
}

// SetAsideDialog explains whether the build continues and invokes the exact action shown.
export function SetAsideDialog({ selection, busy, onClose }: {
  selection: SetAsideSelection | undefined;
  busy: boolean;
  onClose: () => void;
}) {
  const dialog = <ModalDialog id="build-set-aside" open={selection !== undefined}
    title={selection === undefined ? "Set this change aside?" : `Set aside “${selection.title}”?`}
    onClose={onClose}
    footer={<div className="build-confirm-actions">
      <Button variant="primary" onClick={onClose}>{selection?.endsBuild ? "Cancel" : "Keep in build"}</Button>
      <Button variant="secondary" disabled={busy} onClick={() => {
        onClose();
        selection?.confirm();
      }}>Set aside</Button>
    </div>}>
    {selection === undefined ? null : <>
      <strong>{selection.title}</strong>
      {selection.endsBuild ? <p>
        This build will end. Its working copies and commits will be kept.
        {selection.hasDependentChanges ? " You’ll review the changes that depend on it before building them again." : null}
      </p>
        : <p>The Builders will remove this from the code already written, and any dependent changes will return for agreement. Highbay will check every service, then verify the build again.</p>}
    </>}
  </ModalDialog>;
  return typeof document === "undefined" ? dialog : createPortal(dialog, document.body);
}
