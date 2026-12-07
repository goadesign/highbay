// The Build view keeps progress on the active build beside its saved agreements.
import React, { useRef, useState } from "react";
import { createPortal } from "react-dom";
import { channelMessageContent } from "../../domain/conversation";
import type { WorkspaceAddress } from "../../domain/journey";
import { SENDER_TITLES } from "../../domain/roles";
import type { TeamMessage, TeamRoleState } from "../../types";
import { Alert, Button, DropdownItem, DropdownMenu, Icon, LinkButton, ModalDialog, WorkspaceLink } from "../../ui";

// An agreement row links to what the person agreed to and can offer an action for that exact row.
interface BuildAgreementRow {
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
  services: readonly BuildServiceRow[];
  included: readonly BuildAgreementRow[];
  waiting: readonly BuildAgreementRow[];
  proposals: readonly { id: string; title: string; address: WorkspaceAddress; replacement: boolean }[];
  onNavigate: (address: WorkspaceAddress) => void;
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
  return <main className="workspace-main build-page" data-view="build-start-refused">
    <section className="build-progress">
      <h1>The build could not start</h1>
      <Alert variant="warning" role="alert"><p>{reason}</p></Alert>
      <p>Your agreement is saved.</p>
      <div className="workspace-actions">
        <Button variant="primary" disabled={busy} onClick={onRetry}>Retry build now</Button>
        <Button variant="ghost" onClick={onAskArchitect}>Ask Architect</Button>
      </div>
    </section>
    <aside className="build-membership" aria-label="Agreed design">
      <h2>Agreed design</h2>
      {agreedDesign}
    </aside>
  </main>;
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
    <h2>Tests need changes</h2>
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
  return <>
    {flows.length === 0 ? null : <ul aria-label="Agreed flows">{flows.map(({ id, title, address }) => <li key={id}>
      <WorkspaceLink address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>
    </li>)}</ul>}
    <div className="workspace-actions">
      <WorkspaceLink address={walk} onNavigate={onNavigate}>Walk the agreed design</WorkspaceLink>
      <WorkspaceLink address={document} onNavigate={onNavigate}>Read design doc</WorkspaceLink>
    </div>
  </>;
}

// BuildChannelActivity shows the short project-channel window and links to the room.
export function BuildChannelActivity({ messages, roles, onOpenChannel, onOpenTerminal }: {
  messages: readonly TeamMessage[];
  roles: readonly TeamRoleState[];
  onOpenChannel: () => void;
  onOpenTerminal: (role: TeamRoleState) => void;
}) {
  if (messages.length === 0) return null;
  const agents = new Map(roles.map((role) => [role.handle, role]));
  return <section className="build-channel-activity" aria-label="Project channel activity">
    <h2>Project channel</h2>
    <ul>{messages.map((message) => {
      const sender = agents.get(message.sender);
      const role = SENDER_TITLES[message.sender_role];
      const name = sender?.service_key === undefined ? role : `${role} for ${sender.service_key}`;
      const content = channelMessageContent(message.text);
      return <li key={message.id}><p>
        {sender?.has_terminal
          ? <LinkButton variant="text" aria-label={`Open ${name} terminal`} onClick={() => onOpenTerminal(sender)}>
            {name}
          </LinkButton> : <strong>{name}</strong>}
        <span aria-hidden="true"> · </span>
        <span>{content.prose || "Attachment"}</span>
      </p></li>;
    })}</ul>
    <Button variant="ghost" onClick={onOpenChannel}>Open project channel</Button>
  </section>;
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
    {current === undefined ? null : <section aria-label="In the build">
      <div className="workspace-actions project-build-heading">
        <h2>In the build</h2>
        <div className="workspace-actions">
          <WorkspaceLink address={current.address} onNavigate={onNavigate}>Open build</WorkspaceLink>
          {current.verdict === undefined ? null : <WorkspaceLink address={current.verdict} onNavigate={onNavigate}>Review result</WorkspaceLink>}
        </div>
      </div>
      {current.progress === undefined ? null : <p>{current.progress}</p>}
      <ProjectAgreementList label="Active agreements" agreements={current.agreements} onNavigate={onNavigate}
        onSetAside={busy ? undefined : setChangeToSetAside} />
    </section>}
    {groups.map(({ title, agreements, start }) => agreements.length === 0 ? null : (
      <section key={title} aria-label={title}>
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
  return <section aria-label="Set aside">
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
  return <ModalDialog id="pause-build" open={build !== undefined} title="Pause this build?" onClose={onClose}
    footer={<div className="build-confirm-actions">
      <Button variant="primary" onClick={onClose}>Keep building</Button>
      <Button variant="secondary" disabled={busy} onClick={() => {
        onClose();
        build?.pause();
      }}>Pause build</Button>
    </div>}>
    {build === undefined ? null : <>
      <strong>{build.title}</strong>
      <p>Highbay pauses assignments and checks and stops the Builders and Tester it started.
        Your agreements, completed checks, and working copies stay saved. Design and review continue.</p>
    </>}
  </ModalDialog>;
}

// BuildView shows waiting agreements separately from the ones being built.
export function BuildView({
  heading, services, included, waiting, proposals, onNavigate, verdict, onAddWaiting, activity, onTry, agreedDesign, testFeedback, notice, recovery, controls, busy,
}: BuildViewProps) {
  const [changeToSetAside, setChangeToSetAside] = useState<SetAsideSelection>();
  const [buildToRebuild, setBuildToRebuild] = useState<BuildRebuild & { title: string }>();
  const rebuild = controls?.rebuild === undefined ? undefined : { title: controls.title, ...controls.rebuild };
  const membershipTitle = included.length > 1 ? "In the build" : "What you agreed to";
  return <>
    <main className="workspace-main build-page" data-view="build">
      <section className="build-progress" aria-label="Build progress">
        <header className="build-heading">
          <h1>{heading}</h1>
          {rebuild === undefined || busy ? null : <div className="build-heading-actions">
            <BuildActionMenu label="Build options" action="Rebuild from scratch" onSelect={() => setBuildToRebuild(rebuild)} />
          </div>}
        </header>
        {verdict === undefined && onTry === undefined ? null : <div className="workspace-actions">
          {verdict === undefined ? null : <WorkspaceLink address={verdict} onNavigate={onNavigate}>Review result</WorkspaceLink>}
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
              <WorkspaceLink address={address} onNavigate={onNavigate}
                label={replacement ? `Read the update: ${title}` : `Review proposal: ${title}`}>
                {replacement ? "Read the update" : "Review proposal"}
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
          {services.map(({ id, title, detail, checked, address, conflicts }) => <li key={id} data-checked={checked}>
            <strong>{address === undefined ? title : <WorkspaceLink address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>}</strong>
            <span>{detail}</span>
            {conflicts.length === 0 ? null : <ul aria-label="Conflicting files">
              {conflicts.map((file) => <li key={file}><code>{file.split(/(?<=\/)/).map((segment, index) => (
                <React.Fragment key={index}>{index === 0 ? null : <wbr />}{segment}</React.Fragment>
              ))}</code></li>)}
            </ul>}
          </li>)}
        </ul>}
        {activity}
      </section>
      {included.length === 0 && agreedDesign === undefined ? null : <aside className="build-membership" aria-label={membershipTitle}>
        <h2>{membershipTitle}</h2>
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
      </aside>}
    </main>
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
        <p>Rebuild from <code className="build-rebuild-source">{buildToRebuild.source}</code> and discard this build’s unmerged work. Your agreements are kept.</p>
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
  return createPortal(<ModalDialog id="build-set-aside" open={selection !== undefined} title="Set this change aside?"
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
        : <p>The Builders will remove this behavior and check the build again. You’ll review any dependent changes that need a new agreement. Existing commits and working copies are kept.</p>}
    </>}
  </ModalDialog>, document.body);
}
