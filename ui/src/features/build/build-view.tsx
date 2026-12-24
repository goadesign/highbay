// The Build view renders a fixed-geometry List-Detail workspace for the active build:
// a stable left stage list (Prepare, Services, Acceptance tests, Verify) paired with a
// calm right detail pane that keeps failed
// verification reasons visible through repair, and shows an in-place completion hero.
import React, { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { shortCommit } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { BuildAddress, WorkspaceAddress } from "../../domain/journey";
import { serviceBuilderTitle } from "../../domain/roles";
import { compareStartup } from "../../domain/service-startup";
import type {
  AutoVerifyFailure, BuildTargetProgress, BuildVerificationProgress, BuildWorkerBlocker,
  TeamRoleState, WorkspaceAgentActivity,
} from "../../types";
import {
  BuildDetailPane, BuildStatusMark, type BuildFlowLabel, type BuildServiceDetailRow, type BuildWorkerActions,
} from "./build-detail";
import type { VerificationReplyActions } from "./verification-failure-reply";
import {
  buildVerifySummary, buildWorkerStep, buildWorkerSummary, defaultSelectedBuildRow,
  type BuildRowStatus, type BuildSetupStepRow, type BuildStageListItem, type BuildTesterStatus,
} from "./build-model";
import { focusLeftPage, setAsideFocusTarget, useBuildRowFocus } from "./build-row-focus";
import {
  Alert, Badge, BuildScopeCard, Button, DropdownItem, DropdownMenu, Icon, LinkButton, ModalDialog,
  StageLead, WorkspaceLink, WorkspaceStage,
  animateLiveLayout, renderMessageMarkdown,
} from "../../ui";

// An agreement row links to what the person agreed to and can offer an action for that exact row.
export interface BuildAgreementRow {
  id: string;
  title: string;
  address: WorkspaceAddress;
  detail?: string;
  setAside?: SetAsideSelection;
  restore?: () => void;
}

// The confirmation retains the exact action and consequence shown when the menu opened.
export type SetAsideSelection = {
  title: string;
  confirm: () => void;
} & (
  { kind: "included"; endsBuild: boolean; hasDependentChanges: boolean } |
  { kind: "waiting"; id: string; holdsApproval: boolean; blocksOrder: boolean }
);

// A service row displays its latest observed progress, pinned slice owner, and any active blocker.
export type BuildServiceRow = BuildServiceDetailRow;

// A recovery points to the action available for the observed failure.
interface BuildRecovery {
  reason: string;
  action: string;
  recover: () => void;
}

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
  rebuild?: BuildRebuild;
}

// PausableBuild ties the confirmation to the build named in the workspace bar.
export interface PausableBuild {
  title: string;
  pause: () => void;
}

type WorkingCopyReview = Extract<BuildWorkerBlocker["blocker"], { kind: "working_copy_review" }>;

// BuildWaitingAction adds the whole ready group to the current build.
export interface BuildWaitingAction {
  count: number;
  key: string;
  run: () => void;
}

interface BuildViewProps {
  targetID?: string;
  // replacedBuild says this Build replaced the one shown before it: a new
  // numbered Build. The stage keys BuildView by its Build, so what the person
  // selected, focused or opened here never carries into another Build.
  replacedBuild?: boolean;
  heading: string;
  phase?: BuildTargetProgress["phase"];
  paused?: boolean;
  preparationSteps?: readonly BuildSetupStepRow[];
  loadingSlices?: boolean;
  services: readonly BuildServiceRow[];
  testerStatus?: BuildTesterStatus;
  testerRole?: TeamRoleState;
  // testerActivity is the Tester's activity while it owes work, for its actions.
  testerActivity?: WorkspaceAgentActivity;
  // testerReport is that activity while its report shows in Build.
  testerReport?: WorkspaceAgentActivity;
  testerBlocker?: BuildWorkerBlocker;
  verification?: BuildVerificationProgress;
  verificationReplies?: VerificationReplyActions;
  autoVerifyFailure?: AutoVerifyFailure;
  included: readonly BuildAgreementRow[];
  waiting: readonly BuildAgreementRow[];
  proposals: readonly { id: string; title: string; address: WorkspaceAddress; replacement: boolean; deferred: boolean }[];
  discarded?: { id: string; title: string };
  onNavigate: (address: WorkspaceAddress) => void;
  offline?: boolean;
  workerActions?: BuildWorkerActions;
  activityFocusHandle?: string;
  onActivityFocused?: () => void;
  serviceTitles?: ReadonlyMap<string, string>;
  flowLabels?: ReadonlyMap<string, BuildFlowLabel>;
  flowServices?: ReadonlyMap<string, ReadonlySet<string>>;
  singleServiceKey?: string;
  onFocusAgent?: (role: TeamRoleState, opener: HTMLButtonElement) => void;
  onVerifyNow?: () => void;
  serviceStartup?: BuildTargetProgress["service_startup"];
  buildFocus?: BuildAddress;
  onApproveStartup?: (version: string) => void;
  onMessageTester?: () => void;
  copyReviews?: {
    requests: readonly { review: WorkingCopyReview; handle: string; serviceKey: string; role?: TeamRoleState }[];
    recheck: (reviewID: WorkingCopyReview["id"]) => void;
  };
  // files is the open pane of one service Builder's files, beside Build.
  files?: { serviceKey: string; pane: React.ReactNode };
  // onReviewFiles opens a service's live or checked files, at
  // one path from a check when the person chose it.
  onReviewFiles?: (serviceKey: string, lastCheckPath?: string, opener?: HTMLElement) => void;
  verdict?: WorkspaceAddress;
  addWaiting?: BuildWaitingAction;
  agreedDesign?: React.ReactNode;
  testFeedback?: React.ReactNode;
  notice?: string;
  checkNotice?: React.ReactNode;
  testerRecovery?: React.ReactNode;
  onRetryRead?: () => void;
  recovery?: BuildRecovery;
  controls?: BuildRunControls;
  busy: boolean;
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
// grouping a short preview by Story and linking to the complete flow index.
export function AgreedBuildDesign({ flows, allFlows, walk, document, onNavigate }: {
  flows: readonly { id: string; story?: string; title: string; address: WorkspaceAddress }[];
  allFlows: WorkspaceAddress;
  walk?: WorkspaceAddress;
  document: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const limit = 5;
  const visibleFlows = flows.slice(0, limit);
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
    <div className="section-heading">
      <h3>Agreed design</h3>
      <div className="agreed-design-links">
        {walk === undefined ? null : (
          <WorkspaceLink variant="quiet" address={walk} onNavigate={onNavigate}>Walk the agreed design <Icon name="arrow" /></WorkspaceLink>
        )}
        <WorkspaceLink variant="quiet" address={document} onNavigate={onNavigate}>Read design doc <Icon name="arrow" /></WorkspaceLink>
      </div>
    </div>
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
      <WorkspaceLink variant="quiet" address={allFlows} onNavigate={onNavigate}>
        All {flows.length} flows <Icon name="arrow" />
      </WorkspaceLink>
    ) : null}
  </div>;
}

interface ProjectBuildBandProps {
  current?: {
    address: WorkspaceAddress; verdict?: WorkspaceAddress; progress?: string;
    agreements: readonly BuildAgreementRow[]; testerCheckWaiting: boolean;
  };
  waiting: readonly BuildAgreementRow[];
  preparing: readonly BuildAgreementRow[];
  onNavigate: (address: WorkspaceAddress) => void;
  readyToAdd?: Pick<BuildWaitingAction, "count" | "key">;
  busy?: boolean;
  onStart?: () => void;
}

// ProjectBuildBand groups the active build and agreements by their observed relation to it.
export function ProjectBuildBand({
  current, waiting, preparing, onNavigate, readyToAdd, busy = false, onStart,
}: ProjectBuildBandProps) {
  const [changeToSetAside, setChangeToSetAside] = useState<SetAsideSelection>();
  const groups = [
    { title: "Waiting requests", agreements: waiting, start: onStart, readyToAdd, restoresReadingPlace: true },
    { title: "Preparing the next build", agreements: preparing },
  ];
  return <>
    {current === undefined ? null : <section className="project-band" aria-label="In the build">
      <div className="workspace-actions project-build-heading">
        <h2>In the build</h2>
        <div className="workspace-actions">
          <WorkspaceLink variant="quiet" address={current.address} onNavigate={onNavigate}>
            {current.testerCheckWaiting ? "Review paused tests" : "Open build"} <Icon name="chevron" />
          </WorkspaceLink>
          {current.verdict === undefined ? null : <WorkspaceLink variant="accent" address={current.verdict} onNavigate={onNavigate}>Review result</WorkspaceLink>}
        </div>
      </div>
      <div className="project-build-card">
        {current.progress === undefined ? null : <p className="project-build-progress">{current.progress}</p>}
        <BuildAgreementList label="Requests in this build" agreements={current.agreements} onNavigate={onNavigate}
          onSetAside={busy ? undefined : setChangeToSetAside} />
      </div>
    </section>}
    {groups.map(({ title, agreements, start, readyToAdd: ready, restoresReadingPlace }) => agreements.length === 0 ? null : (
      <section key={title} className="project-band" aria-label={title} data-waiting-reading={restoresReadingPlace || undefined}>
        <h2 tabIndex={restoresReadingPlace ? -1 : undefined}>{title}</h2>
        {ready === undefined ? null : (
          <div className="workspace-actions">
            <WorkspaceLink variant="accent" address={{ kind: "build", focus: "waiting-requests", expectedGroup: ready.key }}
              onNavigate={onNavigate}>
              {ready.count === 1 ? "Review the ready request in Build" : `Review ${ready.count} ready requests in Build`}
            </WorkspaceLink>
          </div>
        )}
        <BuildAgreementList label={title} agreements={agreements} onNavigate={onNavigate}
          onSetAside={setChangeToSetAside} busy={busy} />
        {start === undefined ? null : <Button variant="primary" onClick={start} disabled={busy}>Start build</Button>}
      </section>
    ))}
    <SetAsideDialog selection={changeToSetAside} waiting={[...waiting, ...preparing]}
      busy={busy} onClose={() => setChangeToSetAside(undefined)} />
  </>;
}

// BuildRequestsView opens the full current build membership with the saved
// actions for each request.
export function BuildRequestsView({ build, included, setAside, busy, onNavigate }: {
  build: WorkspaceAddress | undefined;
  included: readonly BuildAgreementRow[];
  setAside: readonly BuildAgreementRow[];
  busy: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const [selection, select] = useState<SetAsideSelection>();
  return <>
    <WorkspaceStage>
      <StageLead>
        <div className="workspace-actions">
          <WorkspaceLink address={build ?? { kind: "project" }} onNavigate={onNavigate}>
            {build === undefined ? "Back to Work" : "Back to Build"}
          </WorkspaceLink>
        </div>
        <h1 tabIndex={-1}>Requests in this build</h1>
        {included.length === 0 ? <p>There are no requests in an active build.</p> : (
          <BuildAgreementList label="Requests in this build" agreements={included}
            onNavigate={onNavigate} onSetAside={busy ? undefined : select} />
        )}
        <ProjectSetAside agreements={setAside} onNavigate={onNavigate} busy={busy} />
      </StageLead>
    </WorkspaceStage>
    <SetAsideDialog selection={selection} busy={busy} onClose={() => select(undefined)} />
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
  targetID, replacedBuild = false, heading, phase = "implementing", paused = false, preparationSteps = [], loadingSlices = false,
  services, testerStatus, testerRole, testerActivity, testerReport, testerBlocker,
  verification, verificationReplies, autoVerifyFailure, serviceStartup, buildFocus,
  included, waiting, proposals, discarded, onNavigate,
  offline = false, workerActions, activityFocusHandle, onActivityFocused,
  serviceTitles, flowLabels, flowServices, singleServiceKey, onFocusAgent,
  onVerifyNow, onApproveStartup, onMessageTester, copyReviews, files, onReviewFiles, verdict, addWaiting, agreedDesign,
  testFeedback, notice, checkNotice, testerRecovery, onRetryRead, recovery, controls, busy,
}: BuildViewProps) {
  const [checkingCopy, setCheckingCopy] = useState<WorkingCopyReview["id"]>();
  const [changeToSetAside, setChangeToSetAside] = useState<SetAsideSelection>();
  const [buildToRebuild, setBuildToRebuild] = useState<BuildRebuild & { title: string }>();
  // manualSelection is the row the person chose; focusPinned is the row
  // whose detail they moved focus into.
  const [manualSelection, setManualSelection] = useState<string>();
  const [focusPinned, setFocusPinned] = useState<string>();
  const detailRef = useRef<HTMLElement | null>(null);
  const detailRequested = useRef(false);
  const focusedDestination = useRef<BuildAddress["focus"]>(undefined);
  const focusedWaitingGroup = useRef<string | undefined>(undefined);
  const buildHeading = useRef<HTMLHeadingElement>(null);
  const waitingHeading = useRef<HTMLHeadingElement>(null);
  const addWaitingButton = useRef<HTMLButtonElement>(null);
  const railRef = useRef<HTMLDivElement | null>(null);
  const railLayout = useRef<{ width: number; positions: Map<HTMLElement, number> } | undefined>(undefined);

  useLayoutEffect(() => {
    const rail = railRef.current;
    if (rail === null) return;
    const previous = railLayout.current;
    const items = rail.querySelectorAll<HTMLElement>(
      ".build-waiting > h2, .build-waiting .project-build-agreement, .build-proposal-card, .build-agreement-card",
    );
    const positions = new Map<HTMLElement, number>();
    for (const item of items) positions.set(item, item.offsetTop);
    const width = rail.offsetWidth;
    railLayout.current = { width, positions };
    if (previous === undefined || previous.width !== width) return;
    // Keep each part of the rail readable when a proposal arrives or leaves.
    animateLiveLayout(previous.positions, positions, rail, "--dur-medium", "--ease-decel");
  });

  useEffect(() => {
    if (focusPinned === undefined || detailRef.current === null || typeof document === "undefined") return;
    if (!detailRef.current.contains(document.activeElement)) {
      setFocusPinned(undefined);
    }
  });

  const rebuild = controls?.rebuild === undefined ? undefined : { title: controls.title, ...controls.rebuild };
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
    const isAttention = !paused && (service.blocker !== undefined || (!service.checked && (service.attention === true || service.conflicts.length > 0)));
    const isChecked = service.checked && !isAttention;
    const isActive = !isChecked && !isAttention && !paused && (service.active ?? true);
    const status: BuildRowStatus = isChecked ? "done" : isAttention ? "attention" : isActive ? "active" : "pending";
    const currentStep = isActive ? buildWorkerStep(service.report) : undefined;
    rows.push({
      key: `service:${service.id}`,
      kind: "service",
      title: service.title,
      summary: isChecked ? "Checked" : isActive ? buildWorkerSummary(service.detail, service.report) : service.detail,
      currentStep,
      status,
      pulse: isActive && !offline && (service.rechecking === true || currentStep !== undefined),
      settled: isChecked,
    });
  }
  if (!preparing && testerStatus !== undefined) {
    const isAttention = !testerStatus.ready && (testerStatus.attention || testerBlocker !== undefined);
    const isActive = !testerStatus.ready && !isAttention && !paused && testerStatus.active;
    const status: BuildRowStatus = testerStatus.ready ? "done" : isAttention ? "attention" : isActive ? "active" : "pending";
    const currentStep = isActive ? buildWorkerStep(testerReport) : undefined;
    rows.push({
      key: "tests",
      kind: "tests",
      title: "Acceptance tests",
      summary: isActive ? buildWorkerSummary(testerStatus.label, testerReport) : testerStatus.label,
      currentStep,
      status,
      pulse: status === "active" && !offline && (currentStep !== undefined || testerStatus.state === "reported"),
      settled: testerStatus.ready,
    });
  }
  const servicesChecked = services.length > 0 && services.every((service) => service.checked);
  const awaitingRepairChecks = phase === "repairing" && !paused && !offline && services.length > 0 &&
    !servicesChecked && services.every(service => service.checked || (service.blocker === undefined &&
      service.rechecking !== true && service.report?.state.type === "current" &&
      service.report.state.value.status === "between_steps"));
  const allReady = servicesChecked && (testerStatus === undefined || testerStatus.ready);
  const startupReview = serviceStartup?.progress;
  const startupChanges = useMemo(() => startupReview?.state === "update_review"
    ? compareStartup(startupReview.proposal, startupReview.previous) : undefined, [startupReview]);
  const deferVerifyForLoad = loadingSlices && verification === undefined && phase === "implementing";
  if (!preparing && !setupStopped && !deferVerifyForLoad) {
    const verifyMeta = buildVerifySummary(
      phase, verification, autoVerifyFailure, allReady, paused, serviceStartup, startupChanges?.changed.length,
    );
    const summary = verifyMeta.status !== "pending" ? verifyMeta.summary : paused ? "Paused"
      : servicesChecked ? "Waiting for the acceptance tests" : "Waiting for service checks";
    rows.push({
      key: "verify",
      kind: "verify",
      title: "Verify",
      summary,
      status: verifyMeta.status,
      pulse: verifyMeta.pulse && !offline && !paused,
      settled: verifyMeta.settled,
    });
  }

  const requestedReview = copyReviews?.requests.find(({ handle }) => handle === activityFocusHandle);
  const recoveryService = activityFocusHandle === undefined ? undefined : services.find(service =>
    service.activity?.handle === activityFocusHandle || service.id === requestedReview?.serviceKey);
  const recoveryKey = recoveryService !== undefined ? `service:${recoveryService.id}`
    : activityFocusHandle !== undefined && testerActivity?.handle === activityFocusHandle ? "tests" : undefined;
  const pinnedKey = recoveryKey ?? manualSelection ?? focusPinned ?? (testerRecovery === undefined ? undefined : "tests");
  const activeKey = rows.some((row) => row.key === pinnedKey)
    ? pinnedKey : defaultSelectedBuildRow(rows, phase);
  const selectedRow = rows.find((row) => row.key === activeKey);

  useLayoutEffect(() => {
    const focus = buildFocus?.focus;
    if (focus === undefined) {
      focusedDestination.current = undefined;
      return;
    }
    if (buildFocus?.focus === "waiting-requests") {
      const action = addWaitingButton.current;
      const first = focusedDestination.current !== focus;
      const group = addWaiting?.key;
      const expected = first ? buildFocus.expectedGroup : focusedWaitingGroup.current;
      focusedWaitingGroup.current = group;
      if (!first && (expected === group || document.activeElement !== action && document.activeElement !== document.body)) return;
      const sameGroup = expected !== undefined && expected === group;
      const destination = sameGroup && action !== null && !action.disabled
        ? action : waitingHeading.current ?? buildHeading.current;
      if (destination === null) return;
      focusedDestination.current = focus;
      destination.scrollIntoView?.({ block: "center" });
      destination.focus({ preventScroll: true });
      return;
    }
    if (focusedDestination.current === focus) return;
    if (selectedRow?.kind !== "verify" && rows.some((row) => row.kind === "verify")) {
      setManualSelection("verify");
      return;
    }
    const heading = detailRef.current?.querySelector<HTMLElement>("[data-service-startup-review]");
    if (heading === null || heading === undefined) return;
    focusedDestination.current = focus;
    heading.scrollIntoView({ block: "start" });
    heading.focus({ preventScroll: true });
  });

  useLayoutEffect(() => {
    const detail = detailRef.current;
    if (!busy && checkingCopy !== undefined) {
      if (document.activeElement === document.body) {
        const checked = detail?.querySelector<HTMLElement>(`[data-copy-review="${checkingCopy}"] [data-copy-review-check]`);
        const destination = checked ?? detail?.querySelector<HTMLElement>("h2");
        if (checked === null) destination?.scrollIntoView?.({ block: "nearest" });
        destination?.focus({ preventScroll: true });
      }
      setCheckingCopy(undefined);
    }
    if (requestedReview !== undefined && loadingSlices) return;
    if (requestedReview === undefined && recoveryKey === undefined && !detailRequested.current) return;
    const action = requestedReview !== undefined
      ? detail?.querySelector<HTMLElement>(`[data-copy-review="${requestedReview.review.id}"] [data-copy-review-heading]`)
      : recoveryKey === undefined ? null : detail?.querySelector<HTMLElement>("[data-activity-recovery]:not(:disabled)");
    const destination = action ?? detail?.querySelector<HTMLElement>("h2");
    detailRequested.current = false;
    // A row opened beside the list keeps the page where the person is reading;
    // a detail stacked below the list scrolls into view.
    if (recoveryKey !== undefined || requestedReview !== undefined || detailStacked()) {
      destination?.scrollIntoView?.({ block: recoveryKey === undefined && requestedReview === undefined ? "start" : "center" });
    }
    destination?.focus({ preventScroll: true });
    if (recoveryKey !== undefined) {
      if (manualSelection !== recoveryKey) setManualSelection(recoveryKey);
    }
    if (recoveryKey !== undefined || requestedReview !== undefined) onActivityFocused?.();
  });

  // A new numbered Build replaced the one on screen: its heading takes the
  // focus the earlier Build's controls lost when they left the page. Focus
  // the person or a closing pane already moved elsewhere stays.
  useEffect(() => {
    if (replacedBuild && focusLeftPage()) buildHeading.current?.focus({ preventScroll: true });
  }, []);

  const rowFocus = useBuildRowFocus({
    loadingSlices, rowKeys: rows.map(({ key }) => key), selectedKey: selectedRow?.key,
    filesService: files?.serviceKey, onSelect: (key) => { setFocusPinned(undefined); setManualSelection(key); },
  });

  return <>
    <WorkspaceStage layout="wide" view="build" motionKey={manualSelection}>
      <header className="build-stage-header">
        <div className="build-stage-title">
          <h1 ref={buildHeading} tabIndex={-1}>{heading}</h1>
          {paused && heading !== "Build paused" ? <Badge variant="default">Paused</Badge> : null}
          {awaitingRepairChecks ? <p className="build-stage-note">Waiting for the Builders’ repair checks.</p> : null}
        </div>
        <div className="build-stage-actions">
          {phase === "review_ready" && selectedRow?.kind !== "verify" && verdict !== undefined ? (
            <WorkspaceLink variant="primary" address={verdict} onNavigate={onNavigate}>
              Review result <Icon name="arrow" />
            </WorkspaceLink>
          ) : null}
          {controls?.resume !== undefined ? (
            <Button variant={recovery === undefined ? "primary" : "secondary"} disabled={busy} onClick={controls.resume}>
              Resume build
            </Button>
          ) : controls?.pause === undefined ? null : (
            <Button variant="secondary" aria-label="Pause build" disabled={busy} onClick={controls.pause}>
              <Icon name="pause" /> Pause
            </Button>
          )}
          {rebuild === undefined ? null : (
            <BuildActionMenu label="Build options" action="Rebuild from scratch" disabled={busy}
              onSelect={() => setBuildToRebuild(rebuild)} />
          )}
        </div>
      </header>
      {checkNotice === undefined ? null : <div className="build-alerts">{checkNotice}</div>}
      {rows.some((row) => row.kind === "tests") ? null : testerRecovery}
      {notice === undefined ? null : (
        <div className="build-alerts">
          <Alert variant="warning" role="alert">
            <p>{notice}</p>
            {onRetryRead === undefined ? null : (
              <Button variant="secondary" disabled={busy} onClick={onRetryRead}>Retry reading build</Button>
            )}
          </Alert>
        </div>
      )}
      <div className="build-workspace">
        {/* Keyed by target: each target mounts a fresh rail, so the layout
            memory below never slides its cards from the previous target's
            positions, for example after Add to this build now. */}
        <div key={targetID ?? "no-target"} ref={railRef} className="build-sidebar">
          <ul className="build-list" role="tablist" aria-orientation="vertical" aria-label="Build stages">
            {rows.map((row, index) => {
              const selected = row.key === selectedRow?.key;
              const descriptionID = `build-tab-description-${row.key}`;
              return (
                <li key={row.key} role="presentation">
                  <Button
                    ref={rowFocus.tabRef(row.key)}
                    variant="step"
                    role="tab"
                    id={`build-tab-${row.key}`}
                    aria-label={row.title}
                    aria-describedby={descriptionID}
                    aria-selected={selected}
                    aria-controls="build-stage-detail"
                    tabIndex={selected ? 0 : -1}
                    data-status={row.status}
                    data-build-stage={row.kind}
                    data-checked={row.settled || undefined}
                    onClick={() => {
                      detailRequested.current = detailStacked();
                      rowFocus.select(row.key);
                    }}
                    onKeyDown={(event) => rowFocus.keyDown(event, index)}
                    onFocus={(event) => rowFocus.focused(row.key, event.currentTarget)}
                    onBlur={(event) => rowFocus.blurred(event.currentTarget)}
                  >
                    <BuildStatusMark key={targetID} status={row.status} animated={row.pulse} settle={!paused && !offline} />
                    <span className="build-list-copy">
                      <strong>{row.title}</strong>
                      <span id={descriptionID} className="build-list-description">
                        <span>{row.currentStep?.title ?? row.summary}</span>
                        {row.currentStep?.count === undefined ? null : (
                          <span className="build-list-count">{` · ${row.currentStep.count}`}</span>
                        )}
                      </span>
                    </span>
                  </Button>
                </li>
              );
            })}
          </ul>
          {proposals.length === 0 && discarded === undefined ? null : (
            <section className="build-waiting" aria-label="Proposals">
              <h2>Proposals</h2>
              {discarded === undefined ? null : (
                <div className="build-proposal-card" tabIndex={-1} data-proposal-arrival={`discarded:${discarded.id}`}>
                  <h3>Discarded</h3>
                  <p>{discarded.title}</p>
                  <small>This build doesn’t change.</small>
                </div>
              )}
              {proposals.length === 0 ? null : <ul>
                {proposals.map(({ id, title, address, replacement, deferred }) => {
                  const action = replacement ? "Read the update" : deferred ? "Open" : "Review design";
                  return <li className="build-proposal-card" key={id} tabIndex={deferred ? -1 : undefined}
                    data-proposal-arrival={deferred ? `deferred:${id}` : undefined}>
                    <h3>{deferred ? "Kept for later" : "Ready to review"}</h3>
                    <p>{title}</p>
                    <WorkspaceLink variant="accent" address={address} onNavigate={onNavigate}
                      label={`${action}: ${title}`}>{action}</WorkspaceLink>
                  </li>;
                })}
              </ul>}
            </section>
          )}
          {waiting.length === 0 ? null : (
            <section className="build-waiting" aria-label="Waiting requests">
              <h2 ref={waitingHeading} tabIndex={-1}>Waiting requests</h2>
              {addWaiting === undefined ? null : (
                <Button ref={addWaitingButton} variant="secondary" disabled={busy} onClick={addWaiting.run}>
                  {addWaiting.count === 1 ? "Add to this build now" : `Add ${addWaiting.count} requests to this build`}
                </Button>
              )}
              <BuildAgreementList label="Waiting requests" agreements={waiting} onNavigate={onNavigate}
                onSetAside={setChangeToSetAside} busy={busy} focusArrival />
            </section>
          )}
          {included.length === 0 && agreedDesign === undefined ? null : (
            <BuildScopeCard
              requests={included.slice(0, 3).map((item) => ({
                ...item,
                action: busy || included.length === 1 ? null :
                  <BuildChangeAction item={item} onSelect={setChangeToSetAside} />,
              }))}
              onNavigate={onNavigate}
              headerAction={included.length === 1 && !busy ? (
                <BuildChangeAction item={included[0]} onSelect={setChangeToSetAside} />
              ) : null}
            >
              {included.length <= 3 ? null : (
                <WorkspaceLink variant="quiet" address={{ kind: "build-requests" }} onNavigate={onNavigate}>
                  All {included.length} requests <Icon name="arrow" />
                </WorkspaceLink>
              )}
              {included.length < 2 ? agreedDesign : null}
            </BuildScopeCard>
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
              setFocusPinned(selectedRow.key);
            }
          }}
          onBlurCapture={(event) => {
            const next = event.relatedTarget;
            if (!(next instanceof Node) || !event.currentTarget.contains(next)) {
              setFocusPinned(undefined);
            }
          }}
        >
          <BuildDetailPane
            key={selectedRow?.key}
            targetID={targetID}
            workerActions={workerActions}
            onReviewFiles={onReviewFiles}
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
            testerRecovery={testerRecovery}
            testerRole={testerRole}
            testerActivity={testerActivity}
            testerReport={testerReport}
            testerBlocker={testerBlocker}
            verification={verification}
            verificationReplies={verificationReplies}
            serviceStartup={serviceStartup}
            startupChanges={startupChanges}
            autoVerifyFailure={autoVerifyFailure}
            hasRecovery={recovery !== undefined}
            serviceTitles={serviceTitles}
            flowLabels={flowLabels}
            flowServices={flowServices}
            singleServiceKey={singleServiceKey}
            verdict={verdict}
            testFeedback={testFeedback}
            onNavigate={onNavigate}
            onFocusAgent={onFocusAgent}
            onVerifyNow={onVerifyNow}
            onApproveStartup={onApproveStartup}
            onMessageTester={onMessageTester}
            onOpenRow={(key) => {
              detailRequested.current = true;
              rowFocus.select(key);
            }}
          />
          {copyReviews?.requests.map(({ review, role, serviceKey }) => (
            <Alert key={review.id} variant="warning" data-copy-review={review.id}>
              <h3 className="build-copy-review-title" data-copy-review-heading="" tabIndex={-1}>
                {review.path_count > 0 && (review.checkout.kind === "detached" || review.checkout.name !== review.expected_branch)
                  ? "Uncommitted changes block the branch switch" : "Review the working copy"}
              </h3>
              <div className="build-copy-evidence">
                <p>
                  {selectedRow?.key === `service:${serviceKey}` ? "Last check in "
                    : `Last check of the ${serviceBuilderTitle(serviceKey, serviceTitles, singleServiceKey)}’s copy in `}
                  <code>{displayFilePath(review.folder)}</code>
                  {review.checkout.kind === "on_branch" ? <> on <code>{review.checkout.name}</code></>
                    : <> at commit <code>{shortCommit(review.commit)}</code></>}
                  {" "}found {review.path_count} {review.path_count === 1 ? "file" : "files"}.
                </p>
                {review.path_count === 0 ? null : (
                  <p>
                    {review.checkout.kind === "detached"
                      ? "Create a branch and commit, or stash the changes, including new files. Then check again to resume."
                      : "Commit or stash the changes, including new files, then check again to resume."}
                  </p>
                )}
              </div>
              <div className="workspace-actions">
                <Button variant="primary" disabled={busy || offline} aria-busy={checkingCopy === review.id || undefined}
                  data-copy-review-check="" onClick={() => {
                    setCheckingCopy(review.id);
                    copyReviews.recheck(review.id);
                  }}>
                  {checkingCopy === review.id ? "Checking the copy…" : "Check the copy again"}
                </Button>
                {onReviewFiles === undefined || review.paths.length > 0 || selectedRow?.key === `service:${serviceKey}` ? null : (
                  <Button variant="secondary" disabled={busy || offline}
                    onClick={(event) => onReviewFiles(serviceKey, undefined, event.currentTarget)}>
                    Browse current files
                  </Button>
                )}
                {role === undefined || workerActions === undefined ? null : (
                  <Button variant="secondary" disabled={busy || offline} onClick={() => workerActions.message(role)}>Message Builder</Button>
                )}
                {role === undefined || !role.has_terminal || workerActions === undefined ? null : (
                  <Button variant="secondary" disabled={busy || offline} onClick={(event) => workerActions.terminal(role, event.currentTarget)}>
                    {workerActions.visibleTerminal === role.handle ? "Close terminal" : "Open terminal"}
                  </Button>
                )}
              </div>
              {review.paths.length === 0 ? null : <ul className="build-conflicts" aria-label="Files from the last check">
                {review.paths.map((path, index) => (
                  <li key={index}>
                    {onReviewFiles === undefined ? <code>{displayFilePath(path)}</code> : (
                      <LinkButton variant="text" disabled={busy || offline}
                        onClick={(event) => onReviewFiles(serviceKey, path, event.currentTarget)}>
                        <code>{displayFilePath(path)}</code>
                      </LinkButton>
                    )}
                  </li>
                ))}
                {review.path_count > review.paths.length ? <li>and {review.path_count - review.paths.length} more</li> : null}
              </ul>}
            </Alert>
          ))}
          {recovery === undefined ? null : (
            <Alert variant="warning" role="alert">
              <p>{recovery.reason}</p>
              <Button variant="primary" disabled={busy} onClick={recovery.recover}>{recovery.action}</Button>
            </Alert>
          )}
        </section>
      </div>
    </WorkspaceStage>
    {files?.pane}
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
    <SetAsideDialog selection={changeToSetAside} waiting={waiting}
      busy={busy} onClose={() => setChangeToSetAside(undefined)} />
  </>;
}

// BuildAgreementList keeps each entry on its saved agreement address and omits empty lists.
function BuildAgreementList({ label, agreements, onNavigate, onSetAside, busy, focusArrival }: {
  label: string;
  agreements: readonly BuildAgreementRow[];
  onNavigate: (address: WorkspaceAddress) => void;
  onSetAside?: (selection: SetAsideSelection) => void;
  busy?: boolean;
  focusArrival?: boolean;
}) {
  const listID = useId();
  return agreements.length === 0 ? null : <ul className="workspace-rows" aria-label={label}>
    {agreements.map((item, index) => {
      const noteID = item.detail === undefined ? undefined : `${listID}-${index}`;
      return <li key={item.id} className="project-build-agreement"
        tabIndex={focusArrival ? -1 : undefined} data-proposal-arrival={focusArrival ? `agreed:${item.id}` : undefined}>
        <WorkspaceLink address={item.address} onNavigate={onNavigate}>
          <strong>{item.title}</strong>
        </WorkspaceLink>
        {onSetAside === undefined ? null : <BuildChangeAction item={item} description={noteID}
          disabled={busy} onSelect={onSetAside} />}
        {item.detail === undefined ? null : <p id={noteID} className="project-build-agreement-note">{item.detail}</p>}
      </li>;
    })}
  </ul>;
}

// BuildChangeAction puts Set aside on the row when it can unlock another decision.
function BuildChangeAction({ item, description, disabled, onSelect }: {
  item: BuildAgreementRow;
  description?: string;
  disabled?: boolean;
  onSelect: (selection: SetAsideSelection) => void;
}) {
  const selection = item.setAside;
  if (selection === undefined) return null;
  if (selection.kind === "waiting" && (selection.blocksOrder || selection.holdsApproval)) {
    return <LinkButton variant="text" aria-label={`Set aside ${item.title}`} aria-describedby={description} disabled={disabled}
      onClick={() => onSelect(selection)}>Set aside</LinkButton>;
  }
  const label = selection.kind === "waiting" ? `Actions for waiting request ${item.title}` : `Actions for ${item.title}`;
  return <BuildActionMenu label={label} action="Set aside" disabled={disabled} onSelect={() => onSelect(selection)} />;
}

// BuildActionMenu waits for focus to return to the trigger before opening the confirmation.
function BuildActionMenu({ label, action, disabled, onSelect }: {
  label: string; action: string; disabled?: boolean; onSelect: () => void;
}) {
  const pending = useRef<(() => void) | undefined>(undefined);
  return <DropdownMenu label={label} trigger={<Icon name="more" />} disabled={disabled}
    onClosed={() => {
      const selected = pending.current;
      pending.current = undefined;
      if (!disabled) selected?.();
    }}>
    <DropdownItem onSelect={() => { pending.current = onSelect; }}>{action}</DropdownItem>
  </DropdownMenu>;
}

// SetAsideDialog explains whether the build continues and invokes the exact action shown.
export function SetAsideDialog({ selection, waiting, busy, onClose }: {
  selection: SetAsideSelection | undefined;
  waiting?: readonly BuildAgreementRow[];
  busy: boolean;
  onClose: () => void;
}) {
  const stale = selection?.kind === "waiting" && !waiting?.some(({ id, setAside }) =>
    id === selection.id && setAside?.kind === "waiting" && setAside.holdsApproval === selection.holdsApproval &&
    setAside.blocksOrder === selection.blocksOrder);
  const keep = stale ? "Close" : selection?.kind === "waiting" ? "Keep waiting" : selection?.endsBuild ? "Cancel" : "Keep in build";
  const dialog = <ModalDialog id="build-set-aside" open={selection !== undefined}
    title={selection === undefined ? "Set this request aside?" : `Set aside “${selection.title}”?`}
    onClose={onClose} returnFocusTo={setAsideFocusTarget}
    footer={<div className="build-confirm-actions">
      <Button variant="primary" onClick={onClose}>{keep}</Button>
      {stale ? null : <Button variant="secondary" disabled={busy} onClick={() => {
        onClose();
        selection?.confirm();
      }}>Set aside</Button>}
    </div>}>
    {selection === undefined ? null : <>
      {selection.kind === "included" ? <strong>{selection.title}</strong> : null}
      {stale ? <p>This request changed. Close this dialog and review the request again.</p> : selection.kind === "waiting" ? <>
        <p>You can resume this request from Set aside in Work.</p>
        {selection.holdsApproval ? <p>If you merge this build, it will leave out this fix.</p> : null}
      </> : selection.endsBuild ? <p>
        This build will end. Its working copies and commits will be kept.
        {selection.hasDependentChanges ? " You’ll review the requests that depend on it before building them again." : null}
      </p>
        : <p>The Builders will remove this from the code already written, and any dependent requests will return for agreement. Highbay will check every service, then verify the build again.</p>}
    </>}
  </ModalDialog>;
  return typeof document === "undefined" ? dialog : createPortal(dialog, document.body);
}

// detailStacked reports whether the Build detail sits below the list, as
// build.css arranges at 860px and narrower, so opening a row must bring the
// detail into view.
function detailStacked(): boolean {
  return window.matchMedia("(max-width: 860px)").matches;
}

// useCalmNow refreshes verification attempt ages while the page is visible.
function useCalmNow(active: boolean): number {
  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    if (!active || typeof window === "undefined") return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => {
      if (typeof document === "undefined" || !document.hidden) setNowMs(Date.now());
    }, 30_000);
    return () => window.clearInterval(timer);
  }, [active]);
  return nowMs;
}
