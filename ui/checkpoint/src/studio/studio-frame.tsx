// studio-frame.tsx renders the Studio: one screen-high workspace for a
// system's design. A 48px bar names the system and what is being looked at,
// offers the views (Flows, System (C4), Design Doc), says in one line where
// the work stands, and carries the single button that moves it forward.
// Under it the stage shows the chosen view, or Flows and the system together
// with Split, and a rail beside it shows the team. Below 1080px the Studio
// shows one surface at a time: Design, Team or Terminals.
//
// The frame owns only what the user chose on this screen: the view, Split,
// the rail, the surface, and, for the subject on screen, where each view
// stands (the flow, the walk, the selection on the diagram, the document,
// the option previewed). A view stays on the page once it has been shown, so
// what the user started in it (an answer being written, a zoomed diagram)
// is still there when they come back. Showing another subject starts every
// view afresh. Everything the frame says about the work comes from
// studio-model.ts.

import React, { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import type {
  ApproveAndMergePayload,
  ConfigureModelPayload,
  MergeChangePayload,
  SkepticFindingItem,
  StudioDecisionItem,
  StudioDecisionOptionItem,
} from "../types";
import { changeShortTitle } from "../components/role-labels";
import { Badge, Button } from "../components/shadcn";
import { splitCollapsesRail, stageLayout } from "./stage-layout";
import {
  type PrimaryAction,
  type Status,
  type StudioSubject,
  lifecycle,
  openDecisions,
  primaryAction,
  status,
  subjectBadge,
  teamSize,
  unsettledReviewNotes,
} from "./studio-model";
import { FlowsView } from "./flows-view";
import type { StudioGesture } from "./gestures";
import { DesignDocView } from "./design-doc-view";
import type { StudioPlace } from "./doc-refs";
import type { Badge as Mark } from "../vendor/model-viewer/model-viewer.js";
import { buildMarks } from "./build-overlays";
import { StageNotices } from "./stage-notices";
import { type FlowWalk, walkHighlights } from "./step-through";
import { TeamPanel, TeamStrip } from "./studio-team";
import { EvidenceSheet } from "./evidence-sheet";
import { TryLive } from "./try-live";
import { Workstreams } from "./workstreams";
import { SystemView } from "./system-view";
import { useElementWidth } from "./use-element-width";
import { plural } from "./words";

// StudioView names one of the three views of the stage.
export type StudioView = "flows" | "system" | "doc";

// Drawer names a drawer the frame opens over the stage.
type Drawer = "workstreams" | "live" | "evidence";

// StudioSurface names the one surface shown at a time on a small screen.
export type StudioSurface = "design" | "team" | "terminals";

// VIEW_TITLES names the views in the order of their tabs.
const VIEW_TITLES: ReadonlyArray<readonly [StudioView, string]> = [
  ["flows", "Flows"],
  ["system", "System (C4)"],
  ["doc", "Design Doc"],
];

// SURFACES lists the small-screen surfaces in the order of their tabs.
const SURFACES: readonly StudioSurface[] = ["design", "team", "terminals"];

// SPLIT_VIEWS are the two views Split shows together.
const SPLIT_VIEWS: readonly StudioView[] = ["flows", "system"];

// Preview is the option of a decision whose changes the system's diagram
// shows, named by the decision's key, the option's label and its changes as
// the snapshot held them. held is true when the user asked to keep it.
interface Preview {
  readonly decisionKey: string;
  readonly optionLabel: string;
  readonly deltas: string;
  readonly held: boolean;
}

// ViewPlaces is where each view stands for one subject, named by subjectId:
// the change's ID, or "repository_head" for the design in the repository.
// visited lists the views shown so far, which stay on the page.
interface ViewPlaces {
  readonly subjectId: string;
  readonly flowKey?: string;
  readonly walk: FlowWalk | null;
  readonly selectedKey: string | null;
  readonly docPath?: string;
  readonly preview: Preview | null;
  readonly visited: ReadonlySet<StudioView>;
}

// StudioFrameProps gives the frame the subject to show and the handlers of
// the actions it offers.
export interface StudioFrameProps {
  // subject is what the server returned about the design or Change Card.
  subject: StudioSubject;
  // projectName titles the Studio until the design names its system.
  projectName: string;
  // onPrimaryAction runs when the user presses the bar's single button.
  onPrimaryAction?: (action: PrimaryAction) => void;
  // onOpenChange runs when the user opens another change from the
  // Workstreams drawer, with its ID; onNewChange when they start a new one.
  onOpenChange?: (changeId: string) => void;
  onNewChange?: () => void;
  // onSetBuildQueue, onSetBuildPaused and onDropBuild run the requests of
  // the Workstreams drawer: the queue in its new order, whether the queue is
  // paused, and the change being built with when its build started. Each
  // may return a promise; a rejection's message is shown to the user.
  onSetBuildQueue?: (changeIds: string[]) => Promise<void> | void;
  onSetBuildPaused?: (paused: boolean) => Promise<void> | void;
  onDropBuild?: (changeId: string, startedAt: string) => Promise<void> | void;
  // onStopLiveTarget, onConfigureModel and onAskBuilder run the requests of
  // the Try Live drawer: stop the live target, use another model, and send
  // the Builder a request in the user's words (it alone starts the live
  // target and tries prompt drafts), about one service when it names one.
  onStopLiveTarget?: () => Promise<void> | void;
  onConfigureModel?: (payload: ConfigureModelPayload) => Promise<void> | void;
  onAskBuilder?: (text: string, serviceKey?: string) => Promise<void> | void;
  // onDismissFinding runs when the user dismisses a review note of the
  // Checks drawer, with the reason they gave. It may return a promise; a
  // rejection's message is shown to the user.
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // onReviewRevision, onAdoptRevision and onDeclineRevision run the requests
  // of the Proposed Revision banner; see RevisionHandlers.
  // onApproveAndMerge and onMerge run the request of the Verification
  // Evidence sheet, which the bar's Approve & Merge and Merge open: approve
  // the passed build's report and merge it, or merge the approval on
  // record. They may return a promise; a rejection's message is shown.
  onApproveAndMerge?: (payload: ApproveAndMergePayload) => Promise<void> | void;
  onMerge?: (payload: MergeChangePayload) => Promise<void> | void;
  onReviewRevision?: (revision: string) => void;
  onAdoptRevision?: (revision: string) => Promise<void> | void;
  onDeclineRevision?: (revision: string) => Promise<void> | void;
  // onStartChange runs when the user submits the first goal of a project.
  onStartChange?: (goal: string) => void;
  // onAnswerDecision runs when the user answers a decision of the design,
  // with the label of the option chosen or the user's own words. It may
  // return a promise that settles when the server took or refused the
  // answer; a rejection's message is shown to the user.
  onAnswerDecision?: (decision: StudioDecisionItem, answer: string) => Promise<void> | void;
  // onGesture runs when the user asks for a change on a step of a flow or
  // on its area; the page hands it to the Architect. It may return a
  // promise; a rejection's message is shown to the user as why the change
  // was not sent.
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
  // onSaveLayout runs when the user rearranges a view of the system's
  // diagram, with the view's key and its arrangement as JSON text.
  onSaveLayout?: (viewKey: string, viewLayoutJson: string) => void;
  // onExportSvg runs when the user exports a view of the system's diagram.
  onExportSvg?: (viewKey: string, svg: string) => void;
  // onWriteBaselineLayout runs when the user asks to write the arrangement
  // of the repository's diagram to diagram/layout.json. The System view
  // offers it only for the design in the repository with an arrangement
  // not written yet. A rejection's message is shown to the user.
  onWriteBaselineLayout?: () => Promise<void> | void;
}

// StudioFrame renders the Studio for one subject.
export function StudioFrame({
  subject,
  projectName,
  onPrimaryAction,
  onOpenChange,
  onNewChange,
  onSetBuildQueue,
  onSetBuildPaused,
  onDropBuild,
  onStopLiveTarget,
  onConfigureModel,
  onAskBuilder,
  onDismissFinding,
  onApproveAndMerge,
  onMerge,
  onReviewRevision,
  onAdoptRevision,
  onDeclineRevision,
  onStartChange,
  onAnswerDecision,
  onGesture,
  onSaveLayout,
  onExportSvg,
  onWriteBaselineLayout,
}: StudioFrameProps) {
  const [view, setView] = useState<StudioView>("flows");
  const subjectId = subject.change?.change_id ?? "repository_head";
  // places holds where each view stands for the subject on screen. A new
  // subject starts from nothing: the first flow and document, no walk, no
  // selection and no preview.
  const [places, setPlaces] = useState<ViewPlaces>(() => freshPlaces(subjectId));
  if (places.subjectId !== subjectId) {
    setPlaces(freshPlaces(subjectId));
  }
  const place = useCallback((change: Partial<Omit<ViewPlaces, "subjectId">>) => {
    setPlaces((current) => ({ ...current, ...change }));
  }, []);
  const [split, setSplit] = useState(false);
  // opened is the drawer open over the stage, if one is, with the subject it
  // opened on and the button that opened it, which gets the keyboard back
  // when it closes. The evidence sheet belongs to its subject: it is closed
  // once another subject is on screen.
  const [opened, setOpened] = useState<{ readonly name: Drawer; readonly subjectId: string; readonly opener: HTMLElement } | null>(
    null
  );
  const drawer = opened === null || (opened.name === "evidence" && opened.subjectId !== subjectId) ? null : opened.name;
  const evidenceId = useId();
  const tryLiveId = useId();
  const workstreamsButton = useRef<HTMLButtonElement>(null);
  const workstreamsId = useId();
  const [railOpen, setRailOpen] = useState(true);
  const [surface, setSurface] = useState<StudioSurface>("design");
  const stageRef = useRef<HTMLElement>(null);
  const teamPillRef = useRef<HTMLButtonElement>(null);
  const viewportWidth = useViewportWidth();
  const stageWidth = useElementWidth(stageRef);
  const arrangement = stageLayout(viewportWidth, stageWidth, split);
  const railId = useId();
  const statusId = useId();

  const state = lifecycle(subject);
  const current = status(subject);
  const action = primaryAction(subject);
  const badge = subjectBadge(subject);
  const title = useMemo(() => systemName(subject.studio.model_json) ?? projectName, [subject.studio.model_json, projectName]);
  const single = arrangement.surfaces === "single";
  const welcome = state === "welcome";
  const splitOn = arrangement.split !== "off";

  // selectView shows one view alone: choosing a tab ends Split.
  const selectView = useCallback((next: StudioView) => {
    setView(next);
    setSplit(false);
  }, []);

  // openDrawer opens a drawer over the stage, showing the Design surface on
  // a small screen, and remembers the button that opened it.
  const openDrawer = (name: Drawer, opener: HTMLElement) => {
    setSurface("design");
    setOpened({ name, subjectId, opener });
  };

  // closeDrawer closes the drawer and gives the keyboard back to the button
  // that opened it, or to the Workstreams button once that one is gone.
  const closeDrawer = () => {
    const opener = opened?.opener;
    setOpened(null);
    if (opener !== undefined && opener.isConnected) {
      opener.focus();
    } else {
      workstreamsButton.current?.focus();
    }
  };

  // toggleSplit turns Split on or off. Turning it on collapses the rail when
  // that is what makes room for two views side by side.
  const toggleSplit = () => {
    if (!split && splitCollapsesRail(viewportWidth, stageWidth)) {
      setRailOpen(false);
    }
    setSplit(!split);
  };

  // showDecisions opens the Flows view on the first decision awaiting the
  // user and moves the keyboard to it. A review note that needs a decision
  // shows above every flow; a decision shows with its flow, so the view
  // turns to the flow of the first open decision when no note comes first.
  const showDecisions = useCallback(() => {
    const decision = openDecisions(subject.studio)[0];
    if (unsettledReviewNotes(subject.studio).length === 0 && decision !== undefined) {
      place({ flowKey: decision.flow_key });
    }
    setView("flows");
    setSplit(false);
    setSurface("design");
    requestAnimationFrame(() => {
      const first = stageRef.current?.querySelector<HTMLElement>('.studio-decision[data-open="true"]');
      if (first) {
        first.tabIndex = -1;
        // The top of the item, where its question is, even when the item is
        // taller than the pane.
        first.scrollIntoView({ block: "start" });
        first.focus();
      }
    });
  }, [subject.studio, place]);

  // go shows a place one view asks for in another: a flow, an element of
  // the diagram, a document. Split shows Flows and the diagram together, so
  // only a document turns it off.
  const go = useCallback(
    (to: StudioPlace) => {
      switch (to.view) {
        case "flows":
          place({ flowKey: to.flowKey });
          break;
        case "system":
          place({ selectedKey: to.selectedKey });
          break;
        case "doc":
          place({ docPath: to.path });
          setSplit(false);
          break;
      }
      setView(to.view);
      setSurface("design");
    },
    [place]
  );

  // previewOption shows or clears the preview of an option. A held preview
  // stays while the user points at other options, and holding one shows
  // the diagram.
  const previewOption = useCallback(
    (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => {
      setPlaces((current) => {
        const next =
          hold && option !== null
            ? { decisionKey: decision.key, optionLabel: option.label, deltas: JSON.stringify(option.deltas), held: true }
            : current.preview?.held === true
              ? current.preview
              : option === null
                ? null
                : { decisionKey: decision.key, optionLabel: option.label, deltas: JSON.stringify(option.deltas), held: false };
        return next === current.preview ? current : { ...current, preview: next };
      });
      if (hold) {
        setView("system");
        setSurface("design");
      }
    },
    []
  );
  // releasePreview drops the preview of a decision whose answer is no longer
  // being given: settled, being sent, or gone.
  const releasePreview = useCallback((decision: StudioDecisionItem) => {
    setPlaces((current) =>
      current.preview?.decisionKey === decision.key ? { ...current, preview: null } : current
    );
  }, []);
  const stopPreview = useCallback(() => place({ preview: null }), [place]);
  // The preview shown is the one kept only while its option is still offered
  // with the same changes.
  const previewed = useMemo(() => shownPreview(subject, places.preview), [subject, places.preview]);
  const highlighted = useMemo(() => walkHighlights(subject.studio, places.walk), [subject.studio, places.walk]);
  // While the change is built, each service carries where its slice stands.
  const marks = useMemo(() => buildMarks(subject), [subject]);

  const panes: readonly StudioView[] = splitOn ? SPLIT_VIEWS : [view];
  if (panes.some((pane) => !places.visited.has(pane))) {
    setPlaces({ ...places, visited: new Set([...places.visited, ...panes]) });
  }
  const change = subject.change;

  return (
    <div
      className="studio"
      data-lifecycle={state}
      data-surfaces={arrangement.surfaces}
      data-split={arrangement.split}
      data-rail={railOpen ? "open" : "collapsed"}
      data-surface={single ? surface : undefined}
    >
      <header className="studio-bar" aria-label="Studio">
        <div className="studio-bar-identity">
          <h1 className="studio-title" title={title}>
            {title}
          </h1>
          {/* A project with nothing designed has no subject to label yet. */}
          {!welcome && (
            <Badge className="studio-subject" variant={badge.tone === "neutral" ? "outline" : badge.tone} title={badge.detail}>
              {badge.label}
            </Badge>
          )}
        </div>
        {!welcome && (
          <Button
            ref={workstreamsButton}
            className="studio-workstreams"
            aria-label={change === null ? "Workstreams" : "Workstreams. This change: " + change.summary}
            aria-expanded={drawer === "workstreams"}
            aria-controls={drawer === "workstreams" ? workstreamsId : undefined}
            title={change === null ? undefined : change.summary}
            onClick={(event) => (drawer === "workstreams" ? closeDrawer() : openDrawer("workstreams", event.currentTarget))}
          >
            <span className="studio-workstreams-label">
              {change === null ? "Workstreams" : changeShortTitle(change.summary, change.change_id, 40)}
            </span>
            <span aria-hidden="true">▾</span>
          </Button>
        )}
        {!welcome && (
          <div className="studio-views">
            <ViewTabs view={view} splitOn={splitOn} onSelect={selectView} />
            {!single && (
              <Button
                className="studio-split"
                variant="pill"
                aria-pressed={split}
                title="Show Flows and System (C4) together"
                onClick={toggleSplit}
              >
                Split
              </Button>
            )}
          </div>
        )}
        <div className="studio-bar-end">
          <StatusText id={statusId} current={current} onShowDecisions={showDecisions} />
          <PrimaryButton
            action={action}
            current={current}
            describedBy={statusId}
            onPress={(pressed, button) => {
              // Landing a change opens its evidence; the sheet sends the request.
              if (pressed.kind === "approve_and_merge" || pressed.kind === "merge") {
                openDrawer("evidence", button);
              } else {
                onPrimaryAction?.(pressed);
              }
            }}
          />
          {!single && (
            <Button
              ref={teamPillRef}
              className="studio-team-pill"
              variant="pill"
              aria-expanded={railOpen}
              aria-controls={railId}
              onClick={() => setRailOpen((open) => !open)}
            >
              Team ({teamSize(subject.team)})
            </Button>
          )}
        </div>
      </header>

      <div className="studio-body">
        <main className="studio-stage" ref={stageRef} aria-label="Design" hidden={single && surface !== "design"}>
          {drawer === "workstreams" && (
            <div id={workstreamsId} className="studio-drawer-slot">
              <Workstreams
                changes={subject.workspace?.changes ?? null}
                currentChangeId={change?.change_id ?? null}
                onClose={closeDrawer}
                onOpenChange={
                  onOpenChange === undefined
                    ? undefined
                    : (changeId) => {
                        setOpened(null);
                        onOpenChange(changeId);
                      }
                }
                onNewChange={
                  onNewChange === undefined
                    ? undefined
                    : () => {
                        setOpened(null);
                        onNewChange();
                      }
                }
                onSetBuildQueue={onSetBuildQueue}
                onSetBuildPaused={onSetBuildPaused}
                onDropBuild={onDropBuild}
              />
            </div>
          )}
          {drawer === "evidence" && (
            <div id={evidenceId} className="studio-drawer-slot">
              <EvidenceSheet
                subject={subject}
                onClose={closeDrawer}
                onApproveAndMerge={onApproveAndMerge}
                onMerge={onMerge}
              />
            </div>
          )}
          {drawer === "live" && (
            <div id={tryLiveId} className="studio-drawer-slot">
              <TryLive
                live={subject.workspace?.live ?? null}
                model={subject.workspace?.model ?? null}
                onClose={closeDrawer}
                onStopLiveTarget={onStopLiveTarget}
                onConfigureModel={onConfigureModel}
                onAskBuilder={onAskBuilder}
              />
            </div>
          )}
          <StageNotices
            subject={subject}
            current={current}
            onTryLive={(button) => openDrawer("live", button)}
            revision={{ onReview: onReviewRevision, onAdopt: onAdoptRevision, onDecline: onDeclineRevision }}
          />
          {welcome ? (
            <Welcome onStartChange={onStartChange} />
          ) : (
            <div className="studio-panes">
              {/* Every view shown so far stays on the page, hidden when not
                  shown; a new subject starts them afresh. */}
              {VIEW_TITLES.filter(([name]) => panes.includes(name) || places.visited.has(name)).map(([name]) => (
                <ViewPane
                  key={subjectId + "/" + name}
                  view={name}
                  shown={panes.includes(name)}
                  subject={subject}
                  labelled={splitOn}
                  flowKey={places.flowKey}
                  onChooseFlow={(flowKey) => place({ flowKey })}
                  walk={places.walk}
                  onWalk={(walk) => place({ walk })}
                  highlighted={highlighted}
                  marks={marks}
                  selectedKey={places.selectedKey}
                  onSelect={(selectedKey) => place({ selectedKey })}
                  docPath={places.docPath}
                  onChooseDoc={(docPath) => place({ docPath })}
                  onGo={go}
                  preview={previewed}
                  onPreviewOption={previewOption}
                  onReleasePreview={releasePreview}
                  onStopPreview={stopPreview}
                  onAnswerDecision={onAnswerDecision}
                  onGesture={onGesture}
                  onSaveLayout={onSaveLayout}
                  onExportSvg={onExportSvg}
                  onWriteBaselineLayout={onWriteBaselineLayout}
                />
              ))}
            </div>
          )}
        </main>
        <aside id={railId} className="studio-rail" aria-label="Team" hidden={single && surface === "design"}>
          {single || railOpen ? (
            <TeamPanel
              subject={subject}
              terminalsOnly={single && surface === "terminals"}
              onDismissFinding={onDismissFinding}
            />
          ) : (
            <TeamStrip
              roles={subject.team.roles}
              onOpen={() => {
                // The strip goes away with the press: the keyboard moves
                // to the pill, which now controls the open rail.
                setRailOpen(true);
                teamPillRef.current?.focus();
              }}
            />
          )}
        </aside>
      </div>

      {/* A project with nothing designed shows its one question and nothing else. */}
      {single && !welcome && (
        <nav className="studio-surfaces" aria-label="Surfaces">
          {SURFACES.map((name) => (
            <button
              key={name}
              type="button"
              className="studio-surface-tab"
              aria-current={surface === name ? "page" : undefined}
              onClick={() => setSurface(name)}
            >
              {surfaceLabel(name, teamSize(subject.team))}
            </button>
          ))}
        </nav>
      )}
    </div>
  );
}

// surfaceLabel names a small-screen surface; the team's says how many agents
// it has.
function surfaceLabel(surface: StudioSurface, team: number): string {
  switch (surface) {
    case "design":
      return "Design";
    case "team":
      return "Team (" + team + ")";
    case "terminals":
      return "Terminals";
  }
}

// ViewTabs renders the three view tabs. The arrow keys move between them,
// as in any tab list. With Split on, Flows and the system are both shown and
// both marked; choosing any tab shows that view alone.
function ViewTabs({ view, splitOn, onSelect }: { view: StudioView; splitOn: boolean; onSelect: (view: StudioView) => void }) {
  const tabs = useRef<Array<HTMLButtonElement | null>>([]);
  const onKeyDown = (event: React.KeyboardEvent, index: number) => {
    const step = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
    if (step === 0) {
      return;
    }
    event.preventDefault();
    const next = (index + step + VIEW_TITLES.length) % VIEW_TITLES.length;
    onSelect(VIEW_TITLES[next][0]);
    tabs.current[next]?.focus();
  };
  return (
    <div className="studio-tabs" role="tablist" aria-label="Views" aria-multiselectable={splitOn}>
      {VIEW_TITLES.map(([name, label], index) => {
        const shown = splitOn ? SPLIT_VIEWS.includes(name) : view === name;
        return (
          <button
            key={name}
            ref={(element) => {
              tabs.current[index] = element;
            }}
            type="button"
            role="tab"
            id={"studio-tab-" + name}
            className="studio-tab"
            aria-selected={shown}
            aria-controls={shown ? "studio-pane-" + name : undefined}
            tabIndex={view === name ? 0 : -1}
            onClick={() => onSelect(name)}
            onKeyDown={(event) => onKeyDown(event, index)}
          >
            {label}
          </button>
        );
      })}
    </div>
  );
}

// StatusText says in one line where the work stands. Decisions awaiting the
// user are a button that takes them to the first one.
function StatusText({ id, current, onShowDecisions }: { id: string; current: Status; onShowDecisions: () => void }) {
  if (current.kind === "none") {
    return null;
  }
  if (current.kind === "decisions") {
    return (
      <button
        type="button"
        id={id}
        className="studio-status studio-status-link"
        data-status="decisions"
        onClick={onShowDecisions}
      >
        {plural(current.left, "Decision", "Decisions")} left <span aria-hidden="true">→</span>
      </button>
    );
  }
  const label = statusLabel(current);
  return (
    <span id={id} className="studio-status" role="status" data-status={current.kind} title={label}>
      {label}
    </span>
  );
}

// statusLabel words a status that is not a count of decisions.
function statusLabel(current: Exclude<Status, { kind: "none" } | { kind: "decisions" }>): string {
  switch (current.kind) {
    case "errors":
      return current.architectWorking
        ? "Architect is fixing " + plural(current.errors, "error", "errors") + "…"
        : "Draft has " + plural(current.errors, "error", "errors");
    case "not_evaluated":
      return "Not evaluated yet";
    case "updating":
      return "Updating…";
    case "drafting_services":
      return "Drafting services…";
    case "writing_specs":
      return "Writing service specifications (" + current.done + "/" + current.total + ")…";
    case "issues":
      return current.architectWorking
        ? "Architect is fixing " + plural(current.count, "issue", "issues") + "…"
        : plural(current.count, "issue", "issues") + " to fix";
    case "skeptic_reviewing":
      return "Skeptic reviewing…";
    case "ready":
      return "✓ Ready";
    case "queued":
      return "Waiting to build";
    case "building":
      return current.progress === undefined
        ? "Building…"
        : "Building · " + current.progress.checked + " of " + plural(current.progress.total, "service", "services") + " checked…";
    case "dropped":
      return "Build dropped";
    case "verified":
      return "✓ Verified";
    case "approved":
      return "✓ Approved · not merged yet";
    case "merged":
      return "✓ Merged";
  }
}

// waitingReason says, for the primary button, why agreeing is not possible
// yet.
function waitingReason(current: Status): string {
  switch (current.kind) {
    case "errors":
      return "The newest draft must evaluate first.";
    case "not_evaluated":
      return "The draft has not been evaluated yet.";
    case "updating":
      return "Wait for the update to finish.";
    case "decisions":
      return "Answer " + plural(current.left, "decision", "decisions") + " first.";
    case "drafting_services":
      return "The services are still being drafted.";
    case "writing_specs":
      return "The service specifications are still being written.";
    case "issues":
      return "The evaluation reported " + plural(current.count, "issue", "issues") + " to fix first.";
    default:
      return "";
  }
}

// primaryLabel names the bar's single button.
function primaryLabel(action: Exclude<PrimaryAction, { kind: "none" }>): string {
  switch (action.kind) {
    case "agree_and_build":
      return "Agree & Build";
    case "agree_without_review":
      return "Agree without review";
    case "approve_and_merge":
      return "Approve & Merge…";
    case "merge":
      return "Merge…";
  }
}

// PrimaryButton renders the bar's single button, or nothing when no action
// moves the work forward. While agreeing is not possible yet the button
// stays in its place, drawn as an outline, and says why when focused or
// pointed at.
function PrimaryButton({
  action,
  current,
  describedBy,
  onPress,
}: {
  action: PrimaryAction;
  current: Status;
  describedBy: string;
  onPress?: (action: PrimaryAction, button: HTMLElement) => void;
}) {
  if (action.kind === "none") {
    return null;
  }
  const label = primaryLabel(action);
  const waiting = action.kind === "agree_and_build" && !action.enabled;
  return (
    <Button
      className="studio-primary"
      variant="primary"
      aria-disabled={waiting}
      aria-describedby={waiting ? describedBy : undefined}
      title={waiting ? waitingReason(current) : undefined}
      onClick={(event) => {
        if (!waiting) {
          onPress?.(action, event.currentTarget);
        }
      }}
    >
      {label}
    </Button>
  );
}

// ViewPane renders one view of the stage as a tab panel, hidden while the
// view is not shown.
function ViewPane({
  view,
  shown,
  subject,
  labelled,
  flowKey,
  onChooseFlow,
  walk,
  onWalk,
  highlighted,
  marks,
  selectedKey,
  onSelect,
  docPath,
  onChooseDoc,
  onGo,
  preview,
  onPreviewOption,
  onReleasePreview,
  onStopPreview,
  onAnswerDecision,
  onGesture,
  onSaveLayout,
  onExportSvg,
  onWriteBaselineLayout,
}: {
  view: StudioView;
  shown: boolean;
  subject: StudioSubject;
  labelled: boolean;
  flowKey: string | undefined;
  onChooseFlow: (flowKey: string) => void;
  walk: FlowWalk | null;
  onWalk: (walk: FlowWalk | null) => void;
  highlighted: ReadonlySet<string>;
  marks: ReadonlyMap<string, Mark>;
  selectedKey: string | null;
  onSelect: (key: string | null) => void;
  docPath: string | undefined;
  onChooseDoc: (path: string) => void;
  onGo: (place: StudioPlace) => void;
  preview: { option: StudioDecisionOptionItem; held: boolean } | null;
  onPreviewOption: (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => void;
  onReleasePreview: (decision: StudioDecisionItem) => void;
  onStopPreview: () => void;
  onAnswerDecision?: (decision: StudioDecisionItem, answer: string) => Promise<void> | void;
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
  onSaveLayout?: (viewKey: string, viewLayoutJson: string) => void;
  onExportSvg?: (viewKey: string, svg: string) => void;
  onWriteBaselineLayout?: () => Promise<void> | void;
}) {
  const label = VIEW_TITLES.find(([name]) => name === view)?.[1] ?? "";
  return (
    <section
      className="studio-pane"
      role="tabpanel"
      id={"studio-pane-" + view}
      aria-labelledby={"studio-tab-" + view}
      data-view={view}
      hidden={!shown}
      // A pane scrolls, so the keyboard must be able to reach it even when
      // nothing inside it takes focus.
      tabIndex={0}
    >
      {labelled && <h2 className="studio-pane-title">{label}</h2>}
      {view === "flows" && (
        <FlowsView
          studio={subject.studio}
          flowKey={flowKey}
          onChooseFlow={onChooseFlow}
          walk={walk}
          onWalk={onWalk}
          marks={marks}
          onAnswerDecision={onAnswerDecision}
          onPreviewOption={onPreviewOption}
          onReleasePreview={onReleasePreview}
          onGesture={onGesture}
        />
      )}
      {view === "system" && (
        <SystemView
          studio={subject.studio}
          selectedKey={selectedKey}
          onSelect={onSelect}
          onGo={onGo}
          highlighted={highlighted}
          marks={marks}
          preview={preview}
          onStopPreview={onStopPreview}
          onSaveLayout={onSaveLayout}
          onExportSvg={onExportSvg}
          onWriteBaselineLayout={onWriteBaselineLayout}
        />
      )}
      {view === "doc" && (
        <DesignDocView studio={subject.studio} path={docPath} onChoosePath={onChooseDoc} onGo={onGo} />
      )}
    </section>
  );
}

// freshPlaces is where the views of a subject stand before the user moves:
// the first flow and document, nothing walked, selected or previewed, and
// no view shown yet.
function freshPlaces(subjectId: string): ViewPlaces {
  return { subjectId, walk: null, selectedKey: null, preview: null, visited: new Set() };
}

// shownPreview returns the option a preview shows while the subject still
// offers it: a flow of the snapshot still has the decision, as the Flows
// view shows it, and its option of that label has the same changes.
// Otherwise there is nothing to show.
function shownPreview(
  subject: StudioSubject,
  preview: Preview | null
): { option: StudioDecisionOptionItem; held: boolean } | null {
  if (preview === null) {
    return null;
  }
  const option = subject.studio.flows
    .flatMap((flow) => flow.decisions)
    .find((decision) => decision.key === preview.decisionKey)
    ?.options.find((item) => item.label === preview.optionLabel);
  return option === undefined || JSON.stringify(option.deltas) !== preview.deltas ? null : { option, held: preview.held };
}

// Welcome is the stage of a project with no design yet: one question, one
// field to answer it, and what answering commits to.
function Welcome({ onStartChange }: { onStartChange?: (goal: string) => void }) {
  const [goal, setGoal] = useState("");
  const fieldId = useId();
  const hintId = useId();
  const trimmed = goal.trim();
  return (
    <form
      className="studio-welcome"
      onSubmit={(event) => {
        event.preventDefault();
        if (trimmed !== "") {
          onStartChange?.(trimmed);
        }
      }}
    >
      <h2 className="studio-welcome-title">What should this system do?</h2>
      <label className="studio-welcome-label" htmlFor={fieldId}>
        Describe the first thing it must do, in your own words. The Architect turns it into flows and services you
        review here.
      </label>
      <textarea
        id={fieldId}
        className="highbay-input studio-welcome-goal"
        rows={5}
        value={goal}
        aria-describedby={hintId}
        onChange={(event) => setGoal(event.target.value)}
      />
      <p id={hintId} className="studio-welcome-hint">
        For example: “When a paging alert arrives, open an incident, find the likely cause, and propose a rollback.”
        Nothing is built until you agree to the design.
      </p>
      <Button variant="primary" type="submit" disabled={trimmed === ""}>
        Start designing
      </Button>
    </form>
  );
}

// systemName returns the name the design gives its system, read from the
// model the server generated, or undefined when there is no model yet.
function systemName(modelJson: string): string | undefined {
  if (modelJson === "") {
    return undefined;
  }
  try {
    const model: unknown = JSON.parse(modelJson);
    if (typeof model === "object" && model !== null && "name" in model && typeof model.name === "string" && model.name !== "") {
      return model.name;
    }
  } catch {
    // A model that does not parse has no name to show; the views report it.
  }
  return undefined;
}

// useViewportWidth returns the width of the window, kept current as it is
// resized.
function useViewportWidth(): number {
  const [width, setWidth] = useState(() => window.innerWidth);
  useEffect(() => {
    const update = () => setWidth(window.innerWidth);
    window.addEventListener("resize", update);
    return () => window.removeEventListener("resize", update);
  }, []);
  return width;
}
