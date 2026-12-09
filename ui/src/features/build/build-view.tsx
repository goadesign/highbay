// The Build view keeps progress on the active build beside its saved agreements.
import React, { useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { WorkspaceAddress } from "../../domain/journey";
import type { TeamMessage, TeamRoleState } from "../../types";
import type { BuildSetupStepRow } from "./build-model";
import {
  Alert, Button, DropdownItem, DropdownMenu, Icon, LiveTeamCard, ModalDialog,
  StageLead, StageRail, WorkspaceLink, WorkspaceStage, summarizeWorkingRoles,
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

// A service row displays its latest observed progress on the active build.
interface BuildServiceRow {
  id: string;
  title: string;
  detail: string;
  checked: boolean;
  conflicts: readonly string[];
  address?: WorkspaceAddress;
}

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
  resume?: () => void;
  attachedWorkers: readonly string[];
  rebuild?: BuildRebuild;
}

// PausableBuild ties the confirmation to the build named in the workspace bar.
export interface PausableBuild {
  title: string;
  pause: () => void;
}

interface BuildViewProps {
  heading: string;
  preparationSteps?: readonly BuildSetupStepRow[];
  services: readonly BuildServiceRow[];
  included: readonly BuildAgreementRow[];
  waiting: readonly BuildAgreementRow[];
  proposals: readonly { id: string; title: string; address: WorkspaceAddress; replacement: boolean }[];
  onNavigate: (address: WorkspaceAddress) => void;
  usesTester?: boolean;
  verdict?: WorkspaceAddress;
  onAddWaiting?: () => void;
  activity?: React.ReactNode;
  onTry?: () => void;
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
export function BuildTestFindings({ findings, error, busy, onRetry, onOpenTester }: {
  findings: readonly string[];
  error?: string;
  busy: boolean;
  onRetry: () => void;
  onOpenTester?: () => void;
}) {
  return <section className="build-test-findings" aria-label="Test findings">
    <h2>Test check findings</h2>
    {error === undefined ? <ul>{findings.map((finding, index) => <li key={index}>{finding}</li>)}</ul> : <>
      <p role="alert">{error}</p>
      <Button variant="secondary" disabled={busy} onClick={onRetry}>Retry reading test findings</Button>
    </>}
    {onOpenTester === undefined ? null : <Button variant="secondary" onClick={onOpenTester}>Open Tester’s terminal</Button>}
  </section>;
}

// AgreedBuildDesign opens flows and notes at the exact design the build implements.
export function AgreedBuildDesign({ flows, walk, document, onNavigate }: {
  flows: readonly { id: string; title: string; address: WorkspaceAddress }[];
  walk: WorkspaceAddress;
  document: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <div className="agreed-design-rail">
    {flows.length === 0 ? null : <ul className="agreed-flow-list" aria-label="Agreed flows">{flows.map(({ id, title, address }) => <li key={id}>
      <WorkspaceLink variant="quiet" address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>
    </li>)}</ul>}
    <div className="agreed-design-links">
      <WorkspaceLink variant="accent" address={walk} onNavigate={onNavigate}>Walk the agreed design <Icon name="arrow" /></WorkspaceLink>
      <WorkspaceLink variant="quiet" address={document} onNavigate={onNavigate}>Read design doc <Icon name="arrow" /></WorkspaceLink>
    </div>
  </div>;
}

// BuildChannelActivity composes LiveTeamCard so Build and Request share one channel/heartbeat surface.
export function BuildChannelActivity({
  messages, roles, omitHeartbeatHandles, serviceTitles, singleServiceKey, agentsChannelOpen = false,
  visibleTerminalHandle, onOpenChannel, onFocusAgent, onToggleTerminal, onReplyMessage,
}: {
  messages: readonly TeamMessage[];
  roles: readonly TeamRoleState[];
  omitHeartbeatHandles?: ReadonlySet<string>;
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

// BuildView shows waiting agreements separately from the ones being built.
export function BuildView({
  heading, preparationSteps = [], services, included, waiting, proposals, onNavigate, usesTester = true, verdict, onAddWaiting, activity, onTry, agreedDesign, testFeedback, notice, recovery, controls, busy,
}: BuildViewProps) {
  const [changeToSetAside, setChangeToSetAside] = useState<SetAsideSelection>();
  const [buildToRebuild, setBuildToRebuild] = useState<BuildRebuild & { title: string }>();
  const rebuild = controls?.rebuild === undefined ? undefined : { title: controls.title, ...controls.rebuild };
  const membershipTitle = included.length > 1 ? "In the build" : "What you agreed to";
  const allChecked = services.length > 0 && services.every((item) => item.checked);
  return <>
    <WorkspaceStage layout="split" view="build">
      <StageLead label="Build progress">
        <header className="build-heading">
          <h1>{heading}</h1>
          {rebuild === undefined || busy ? null : <div className="build-heading-actions">
            <BuildActionMenu label="Build options" action="Rebuild from scratch" onSelect={() => setBuildToRebuild(rebuild)} />
          </div>}
        </header>
        {preparationSteps.length === 0 ? null : (
          <section className="build-prep-card" aria-label="Build setup progress">
            <p className="stage-subtitle">
              {controls?.resume !== undefined
                ? "Build is paused — setup is finishing in the background; work waits until you resume."
                : "Your agreement is saved. Highbay is preparing the build in the background; work starts automatically once ready."}
            </p>
            <ol className="build-prep-steps">
              {preparationSteps.map((step) => (
                <li key={step.key} data-status={step.status} aria-current={step.status === "active" ? "step" : undefined}>
                  <span className="build-prep-mark" aria-hidden="true">
                    {step.status === "done" ? <Icon name="check" /> : null}
                  </span>
                  <span>{step.label}</span>
                </li>
              ))}
            </ol>
          </section>
        )}
        {services.length > 0 && verdict === undefined && controls?.resume === undefined ? (
          <p className="stage-subtitle">
            {allChecked
              ? usesTester
                ? "Each service passed its own check. The Tester’s tests compiled and declare every required scenario. Highbay is running them against the assembled build."
                : "Each service passed its own check. Highbay is running the evaluation suite against the assembled build."
              : usesTester
                ? "The Builders implement each service, and the Tester writes tests from your flows. Highbay checks each service, then runs verification on the assembled build."
                : "The Builders implement each service. Highbay checks each service, then runs the evaluation suite on the assembled build."}
          </p>
        ) : null}
        {verdict === undefined && onTry === undefined ? null : <div className="workspace-actions">
          {verdict === undefined ? null : <WorkspaceLink variant="primary" address={verdict} onNavigate={onNavigate}>Review result</WorkspaceLink>}
          {onTry === undefined ? null : <Button variant="secondary" onClick={onTry}>Try running services</Button>}
        </div>}
        {notice === undefined ? null : <Alert variant="warning" role="alert"><p>{notice}</p></Alert>}
        {recovery === undefined ? null : <Alert variant="warning">
          <p>{recovery.reason}</p>
          <Button variant="primary" disabled={busy} onClick={recovery.recover}>{recovery.action}</Button>
        </Alert>}
        {controls?.resume === undefined ? null : <div className="build-resume">
          {controls.attachedWorkers.length === 0 ? null : <p>
            Still open in your terminals<br />{new Intl.ListFormat("en").format(controls.attachedWorkers)}
          </p>}
          <Button variant={recovery === undefined ? "primary" : "secondary"} disabled={busy} onClick={controls.resume}>
            Resume build
          </Button>
        </div>}
        {testFeedback}
        {proposals.length === 0 ? null : <section className="build-waiting">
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
        </section>}
        {waiting.length === 0 ? null : <section className="build-waiting">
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
        </section>}
        {services.length === 0 ? null : <ul className="build-services" aria-label="Services">
          {services.map(({ id, title, detail, checked, address, conflicts }) => (
            <li key={id} data-checked={checked} data-active={!checked && controls?.resume === undefined || undefined}>
              <strong>{address === undefined ? title : <WorkspaceLink address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>}</strong>
              <span>{detail}</span>
              {conflicts.length === 0 ? null : <ul aria-label="Conflicting files">
                {conflicts.map((file) => <li key={file}><code>{file.split(/(?<=\/)/).map((segment, index) => (
                  <React.Fragment key={index}>{index === 0 ? null : <wbr />}{segment}</React.Fragment>
                ))}</code></li>)}
              </ul>}
            </li>
          ))}
        </ul>}
        {activity}
      </StageLead>
      {included.length === 0 && agreedDesign === undefined ? null : (
        <StageRail title={membershipTitle} label={membershipTitle}>
          <div className="build-membership">
            {included.length === 0 ? null : <ul>
              {included.map((item, index) => <li key={item.id}>
                <div>
                  <WorkspaceLink address={item.address} onNavigate={onNavigate}>{item.title}</WorkspaceLink>
                  {item.detail === undefined ? null : <small>{item.detail}</small>}
                </div>
                {busy ? null : <BuildChangeMenu item={item} index={index} count={included.length} onSelect={setChangeToSetAside} />}
              </li>)}
            </ul>}
            {included.length < 2 ? agreedDesign : null}
          </div>
        </StageRail>
      )}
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
    <DropdownItem onSelect={() => {
      pending.current = onSelect;
    }}>{action}</DropdownItem>
  </DropdownMenu>;
}

// SetAsideDialog explains whether the build continues and invokes the exact action shown.
export function SetAsideDialog({ selection, busy, onClose }: {
  selection: SetAsideSelection | undefined;
  busy: boolean;
  onClose: () => void;
}) {
  return createPortal(<ModalDialog id="build-set-aside" open={selection !== undefined}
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
  </ModalDialog>, document.body);
}
