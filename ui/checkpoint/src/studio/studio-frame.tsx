// studio-frame.tsx renders the Studio: one screen-high workspace for a
// system's design. A 48px bar names, as a breadcrumb, the system and the
// change being looked at (which opens the Changes drawer with the change's
// details), offers the views (Flows, System (C4), Design Doc), says in one
// line where the work stands, and carries the single button that moves it
// forward. Under it the stage shows the chosen view, or Flows and the system
// together with Split, and a rail beside it shows the team; a button on the
// rail's edge hides it to a strip and shows it again. Below 1080px the Studio
// shows one surface at a time: Design, Chat & team (Team when there is no
// conversation) or Terminals.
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
  RefineChangeContext,
  SkepticFindingItem,
  StudioDecisionItem,
  TeamRoleState,
  StudioDecisionOptionItem,
  VerificationReviewResult,
} from "../types";
import { Badge, Button } from "../components/shadcn";
import { splitCollapsesRail, stageLayout } from "./stage-layout";
import {
  type BuildRequest,
  type PrimaryAction,
  type Status,
  type StudioSubject,
  draftProgress,
  lifecycle,
  primaryAction,
  status,
  subjectBadge,
  teamSize,
} from "./studio-model";
import { PrimaryButton, SPLIT_VIEWS, StatusText, type StudioView, VIEW_TITLES, ViewTabs } from "./studio-bar";
import type { StudioGesture } from "./gestures";
import type { StudioPlace } from "./doc-refs";
import { buildMarks } from "./build-overlays";
import { StageNotices } from "./stage-notices";
import { architectRequest, refreshRequest } from "./build-notices";
import { switcherWords } from "./change-details";
import { type FlowWalk, walkHighlights } from "./step-through";
import { TeamPanel, TeamStrip } from "./studio-team";
import { EvidenceSheet } from "./evidence-sheet";
import { TryLive } from "./try-live";
import { Workstreams } from "./workstreams";
import { type AskedStep, type AskedSteps, pendingSteps } from "./flows-view";
import type { DecisionsRequest } from "./needs-you";
import type { ReviewTarget } from "./needs-you-model";
import { type Preview, ViewPane, shownPreview } from "./view-pane";
import { PendingConfirm } from "./pending-confirm";
import { Welcome } from "./welcome";
import { useElementWidth } from "./use-element-width";
import { useNewChange } from "./new-change";

// Drawer names a drawer the frame opens over the stage.
type Drawer = "workstreams" | "live" | "evidence";

// DrawerPart names the part of a drawer brought into view as it opens: its
// top, or, in the Changes drawer, the row of the change's details that says
// what the change changes.
type DrawerPart = "top" | "changes";

// StudioSurface names the one surface shown at a time on a small screen.
export type StudioSurface = "design" | "team" | "terminals";

// SURFACES lists the small-screen surfaces in the order of their tabs.
const SURFACES: readonly StudioSurface[] = ["design", "team", "terminals"];

// ViewPlaces is where each view stands for one subject, named by subjectId:
// the change's ID, or "repository_head" for the design in the repository.
// visited lists the views shown so far, which stay on the page. jumps
// counts the selections asked from outside the diagram (a reference, Show
// what changed on the diagram): each turns the System view to a view that
// draws what it selects, also when it selects the same element again.
interface ViewPlaces {
  readonly subjectId: string;
  readonly flowKey?: string;
  readonly walk: FlowWalk | null;
  readonly selectedKey: string | null;
  readonly jumps: number;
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
  // onPrimaryAction runs when the user presses the bar's single button to
  // agree to the change (with or without the Skeptic's review). It may
  // return a promise; a rejection's message is shown under the bar. The
  // frame runs the bar's other actions itself, with the handlers below.
  onPrimaryAction?: (action: PrimaryAction) => Promise<void> | void;
  // onOpenChange runs when the user opens another change from the
  // Changes drawer, with its ID. onNewChange sends the Architect the
  // user's request for a new change, written in that drawer; it may return
  // a promise, and a rejection's message is shown with the request kept.
  onOpenChange?: (changeId: string) => void;
  onNewChange?: (request: string) => Promise<void> | void;
  // onSetBuildQueue, onSetBuildPaused and onDropBuild run the requests of
  // the Changes drawer: the queue in its new order, whether the queue is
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
  // onStartBuild, onStartWorkers and onAskArchitect run the requests of the
  // build notices: start the build of the agreed change, start the team's
  // agents that are not running, and send the Architect a request about the
  // change; see BuildHandlers. The bar's Ask Architect to refresh uses
  // onAskArchitect too.
  onStartBuild?: (request: BuildRequest) => Promise<void> | void;
  onStartWorkers?: () => Promise<void> | void;
  onAskArchitect?: (text: string, context: RefineChangeContext) => Promise<void> | void;
  // onDismissFinding runs when the user dismisses a review note in the
  // "Needs your decision" panel of the Flows view, with the reason they
  // gave. It may return a promise; a rejection's message is shown to the
  // user.
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // onReviewRevision, onAdoptRevision and onDeclineRevision run the requests
  // of the Proposed Revision banner; see RevisionHandlers.
  // onApproveAndMerge and onMerge run the request of the Verification
  // Evidence sheet, which the bar's Approve & Merge and Merge open: approve
  // the passed build's report and merge it, or merge the approval on
  // record. They may return a promise; a rejection's message is shown.
  onApproveAndMerge?: (payload: ApproveAndMergePayload) => Promise<void> | void;
  onMerge?: (payload: MergeChangePayload) => Promise<void> | void;
  // onRefreshEvidence reads the evidence of the change again: the review of
  // its passed build's run and the list of its runs. It may return a
  // promise; a rejection's message is shown in the sheet.
  onRefreshEvidence?: () => Promise<void> | void;
  // checking is true while the page reads the subject again: landing the
  // change waits for that read, which may change whether it can land.
  checking?: boolean;
  // onReadRun reads the review of a verification run the user chose in the
  // evidence sheet; it rejects with the reason it could not be read.
  onReadRun?: (runId: string, signal: AbortSignal) => Promise<VerificationReviewResult>;
  onReviewRevision?: (revision: string) => void;
  onAdoptRevision?: (revision: string) => Promise<void> | void;
  onDeclineRevision?: (revision: string) => Promise<void> | void;
  // onStartChange sends the first goal of a project to the Architect. It may
  // return a promise; a rejection's message is shown with the goal kept.
  onStartChange?: (goal: string) => Promise<void> | void;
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
  // rail is the conversation with the Architect, shown at the top of the
  // Team rail and of the Team surface of a small screen. menu holds the
  // page's own controls (agent settings, support information), at the end
  // of the bar. onOpenTerminal opens an agent's terminal from the button
  // that asked, or closes it when it is the one open; terminalOpen names
  // the role whose terminal is open, if any.
  rail?: React.ReactNode;
  menu?: React.ReactNode;
  onOpenTerminal?: (role: TeamRoleState, invoker: HTMLElement) => void;
  terminalOpen?: string;
  // railWidth is the width in pixels the user gave the rail, null for the
  // Studio's own. railMaximized gives the rail the whole width of a wide
  // screen, as the conversation asks when the user maximizes it.
  railWidth?: number | null;
  railMaximized?: boolean;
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
  onStartBuild,
  onStartWorkers,
  onAskArchitect,
  onDismissFinding,
  onApproveAndMerge,
  onMerge,
  onRefreshEvidence,
  checking = false,
  onReadRun,
  onReviewRevision,
  onAdoptRevision,
  onDeclineRevision,
  onStartChange,
  onAnswerDecision,
  onGesture,
  onSaveLayout,
  onExportSvg,
  onWriteBaselineLayout,
  rail,
  menu,
  onOpenTerminal,
  terminalOpen,
  railWidth = null,
  railMaximized = false,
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
  // movePlaces changes where the views stand, for the subject the frame was
  // drawn for: every place a view asks for goes through it, so that a view
  // asking once another subject is on screen, as when a reply to a request
  // made on the earlier subject lands, changes nothing. The subject is
  // compared as the change is applied, against the places it would change.
  const movePlaces = useCallback(
    (change: (current: ViewPlaces) => ViewPlaces) => {
      setPlaces((current) => (current.subjectId === subjectId ? change(current) : current));
    },
    [subjectId]
  );
  const place = useCallback(
    (change: Partial<Omit<ViewPlaces, "subjectId">>) => movePlaces((current) => ({ ...current, ...change })),
    [movePlaces]
  );
  const [split, setSplit] = useState(false);
  // opened is the drawer open over the stage, if one is, with the subject it
  // opened on, the button that opened it, which gets the keyboard back when
  // it closes, and the part of it to bring into view as it opens: its top,
  // or what the change changes, in the Changes drawer's details. The
  // evidence sheet belongs to its subject: it is closed once another subject
  // is on screen.
  const [opened, setOpened] = useState<{
    readonly name: Drawer;
    readonly subjectId: string;
    readonly opener: HTMLElement;
    readonly part: DrawerPart;
  } | null>(null);
  // The evidence sheet of a subject no longer on screen is closed for good,
  // so that it does not open again when that subject comes back.
  if (opened !== null && opened.name === "evidence" && opened.subjectId !== subjectId) {
    setOpened(null);
  }
  const drawer = opened === null || (opened.name === "evidence" && opened.subjectId !== subjectId) ? null : opened.name;
  const evidenceId = useId();
  const tryLiveId = useId();
  const workstreamsButton = useRef<HTMLButtonElement>(null);
  const workstreamsId = useId();
  const [railOpen, setRailOpen] = useState(true);
  const [surface, setSurface] = useState<StudioSurface>("design");
  const stageRef = useRef<HTMLElement>(null);
  const frameRef = useRef<HTMLDivElement>(null);
  // The width the user gave the rail replaces the Studio's own.
  useEffect(() => {
    const frame = frameRef.current;
    if (frame === null) {
      return;
    }
    if (railWidth === null) {
      frame.style.removeProperty("--studio-rail-custom-width");
    } else {
      frame.style.setProperty("--studio-rail-custom-width", railWidth + "px");
    }
  }, [railWidth]);
  // railToggle is the button on the rail's edge, which keeps the keyboard
  // when the strip of the collapsed rail opens it.
  const railToggle = useRef<HTMLButtonElement>(null);
  const viewportWidth = useViewportWidth();
  const stageWidth = useElementWidth(stageRef);
  const arrangement = stageLayout(viewportWidth, stageWidth, split);
  const railId = useId();
  const statusId = useId();
  // pressing names the subjects whose bar request is running; refused holds
  // why the last one did not go through, for the subject it was about. Both
  // belong to their subject: another subject's button is never busy with
  // it, a refusal arriving once another subject is on screen is not said,
  // and a refusal is dropped once another subject is on screen.
  const [pressing, setPressing] = useState<ReadonlySet<string>>(new Set());
  const [refused, setRefused] = useState<{ readonly subjectId: string; readonly message: string } | null>(null);
  if (refused !== null && refused.subjectId !== subjectId) {
    setRefused(null);
  }
  // asked holds the steps the user asked the Architect to change on the
  // subject on screen, named by askedOn: a change and the revision proposed
  // for it are different subjects, and another subject starts with none. A
  // request that settles once its subject is gone changes nothing.
  // confirming is the bar action the user pressed while some of those
  // changes are not in the design yet, waiting for the user to confirm it.
  const askedOn = subjectId + "/" + subject.studio.subject_kind;
  // askAboutChange hands the Architect words about the change on screen, at
  // its newest revision; with no change on screen there is no one to ask.
  const askAboutChange =
    onAskArchitect === undefined || subject.change === null
      ? undefined
      : (text: string) => {
          const request = architectRequest(subject, text);
          return request === undefined ? undefined : onAskArchitect(request.text, request.context);
        };
  const [asked, setAsked] = useState<{ readonly subjectKey: string; readonly steps: AskedSteps }>({
    subjectKey: askedOn,
    steps: new Map(),
  });
  if (asked.subjectKey !== askedOn) {
    setAsked({ subjectKey: askedOn, steps: new Map() });
  }
  // decisionsAsked is, for the subject on screen, the user's latest request
  // from the bar or the Team rail for what awaits their decision; the Flows
  // view opens what it names at each new nonce. Another subject starts from
  // none.
  const [decisionsAsked, setDecisionsAsked] = useState<{
    readonly subjectKey: string;
    readonly request: DecisionsRequest;
  }>({ subjectKey: askedOn, request: NO_REQUEST });
  if (decisionsAsked.subjectKey !== askedOn) {
    setDecisionsAsked({ subjectKey: askedOn, request: NO_REQUEST });
  }
  const recordAsked = useCallback(
    (key: string, entry: AskedStep | null) => {
      setAsked((before) => {
        if (before.subjectKey !== askedOn) {
          return before;
        }
        const steps = new Map(before.steps);
        if (entry === null) {
          steps.delete(key);
        } else {
          steps.set(key, entry);
        }
        return { subjectKey: before.subjectKey, steps };
      });
    },
    [askedOn]
  );
  const [confirming, setConfirming] = useState<{
    readonly subjectKey: string;
    readonly action: PrimaryAction;
    readonly button: HTMLElement;
  } | null>(null);
  // shownSubject is the subject on screen, for requests that settle later.
  const shownSubject = useRef(subjectId);
  useEffect(() => {
    shownSubject.current = subjectId;
  }, [subjectId]);
  // newChange is the request for a new change the user writes in the
  // Changes drawer, kept while the drawer is closed.
  const newChange = useNewChange(onNewChange);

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
  // a small screen, at the part asked, and remembers the button that opened
  // it.
  const openDrawer = (name: Drawer, opener: HTMLElement, part: DrawerPart = "top") => {
    setSurface("design");
    setOpened({ name, subjectId, opener, part });
  };

  // closeDrawer closes the drawer and gives the keyboard back to the button
  // that opened it, or to the bar's change switcher once that one is gone.
  const closeDrawer = () => {
    const opener = opened?.opener;
    setOpened(null);
    if (opener !== undefined && opener.isConnected) {
      opener.focus();
    } else {
      workstreamsButton.current?.focus();
    }
  };

  // barRequest returns the request the bar's button sends for an action, or
  // undefined when the page gave no handler for it.
  const barRequest = (pressed: PrimaryAction): (() => Promise<void> | void) | undefined => {
    switch (pressed.kind) {
      case "queue_build": {
        const changes = subject.workspace?.changes;
        const changeId = subject.change?.change_id;
        return onSetBuildQueue === undefined || changes === undefined || changeId === undefined
          ? undefined
          : () => onSetBuildQueue([...changes.build_queue.map((entry) => entry.change_id), changeId]);
      }
      case "resume_builds":
        return onSetBuildPaused === undefined ? undefined : () => onSetBuildPaused(false);
      case "ask_refresh": {
        const request = refreshRequest(subject);
        return onAskArchitect === undefined || request === undefined
          ? undefined
          : () => onAskArchitect(request.text, request.context);
      }
      default:
        return onPrimaryAction === undefined ? undefined : () => onPrimaryAction(pressed);
    }
  };

  // pressable is true when the page gave the handler the bar's button needs:
  // landing a change needs the evidence sheet's request, every other action
  // its own.
  const pressable = (pressed: PrimaryAction): boolean => {
    switch (pressed.kind) {
      case "approve_and_merge":
        return onApproveAndMerge !== undefined;
      case "merge":
        return onMerge !== undefined;
      default:
        return barRequest(pressed) !== undefined;
    }
  };

  // pending names the steps the user asked the Architect to change whose
  // change the design on screen does not show yet.
  const pending = useMemo(
    () => (asked.subjectKey === askedOn ? pendingSteps(subject.studio, asked.steps) : []),
    [asked, askedOn, subject.studio]
  );
  // confirmShown is true while the confirmation still asks the right thing:
  // the subject is the one it was asked on, a change is still pending, and
  // the bar still offers the same action, enabled. Otherwise it is dropped,
  // and the keyboard it held goes back to the bar's button.
  const confirmShown =
    confirming !== null &&
    confirming.subjectKey === askedOn &&
    pending.length > 0 &&
    action.kind === confirming.action.kind &&
    landsOrAgrees(action) &&
    !(action.kind === "agree_and_build" && !action.enabled) &&
    pressable(action);
  useEffect(() => {
    if (confirming !== null && !confirmShown) {
      setConfirming(null);
      if ((document.activeElement === null || document.activeElement === document.body) && confirming.button.isConnected) {
        confirming.button.focus();
      }
    }
  }, [confirming, confirmShown]);

  // shownStatus is what the bar says: while the design does not show a
  // change the user asked for, it says so in place of a status that invites
  // agreeing or landing (the button still asks to confirm).
  const shownStatus: Status =
    pending.length > 0 &&
    (current.kind === "ready" || current.kind === "skeptic_reviewing" || current.kind === "verified" || current.kind === "approved")
      ? { kind: "asked", steps: pending.length }
      : current;

  // pressBar runs what the bar's button does. While a change the user asked
  // for is not in the design yet, agreeing or landing first asks the user to
  // confirm, under the bar: the server's verdict does not know of the
  // request, and agreeing or landing now goes ahead without it.
  const pressBar = (pressed: PrimaryAction, button: HTMLElement) => {
    if (pending.length > 0 && landsOrAgrees(pressed)) {
      setConfirming({ subjectKey: askedOn, action: pressed, button });
      return;
    }
    runBar(pressed, button);
  };

  // runBar runs what the bar's button does. Landing a change opens its
  // evidence, where the sheet sends the request; every other action sends
  // its request at once, and a refusal is said under the bar.
  const runBar = (pressed: PrimaryAction, button: HTMLElement) => {
    setConfirming(null);
    if (pressed.kind === "approve_and_merge" || pressed.kind === "merge") {
      openDrawer("evidence", button);
      return;
    }
    const request = barRequest(pressed);
    if (request === undefined || pressing.has(subjectId)) {
      return;
    }
    const pressedOn = subjectId;
    setPressing((running) => new Set(running).add(pressedOn));
    setRefused(null);
    void (async () => {
      try {
        await request();
      } catch (problem) {
        if (shownSubject.current === pressedOn) {
          setRefused({ subjectId: pressedOn, message: problem instanceof Error ? problem.message : String(problem) });
        }
      } finally {
        setPressing((running) => {
          const still = new Set(running);
          still.delete(pressedOn);
          return still;
        });
      }
    })();
  };

  // toggleSplit turns Split on or off. Turning it on collapses the rail when
  // that is what makes room for two views side by side.
  const toggleSplit = () => {
    if (!split && splitCollapsesRail(viewportWidth, stageWidth)) {
      setRailOpen(false);
    }
    setSplit(!split);
  };

  // showDecisions shows the Flows view alone and asks it for what awaits
  // the user's decision: target in its "Needs your decision" panel (an item,
  // in its flow, or the review notes listed for the record), or, without
  // one, the first open item, with the keyboard there.
  const showDecisions = useCallback((target: ReviewTarget | undefined) => {
    setView("flows");
    setSplit(false);
    setSurface("design");
    setDecisionsAsked((was) => ({ subjectKey: was.subjectKey, request: { nonce: was.request.nonce + 1, target } }));
  }, []);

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
          movePlaces((current) => ({ ...current, selectedKey: to.selectedKey, jumps: current.jumps + 1 }));
          break;
        case "doc":
          place({ docPath: to.path });
          setSplit(false);
          break;
      }
      setView(to.view);
      setSurface("design");
    },
    [place, movePlaces]
  );

  // previewOption shows or clears the preview of an option. A held preview
  // stays while the user points at other options, and holding one shows
  // the diagram.
  const previewOption = useCallback(
    (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => {
      movePlaces((current) => {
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
    [movePlaces]
  );
  // releasePreview drops the preview of a decision whose answer is no longer
  // being given: settled, being sent, or gone.
  const releasePreview = useCallback(
    (decision: StudioDecisionItem) => {
      movePlaces((current) => (current.preview?.decisionKey === decision.key ? { ...current, preview: null } : current));
    },
    [movePlaces]
  );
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
  const switcher = switcherWords(subject);

  return (
    <div
      className="studio"
      data-subject={subjectId}
      data-lifecycle={state}
      data-surfaces={arrangement.surfaces}
      data-split={arrangement.split}
      ref={frameRef}
      data-rail={railMaximized && !single ? "maximized" : railOpen ? "open" : "collapsed"}
      data-surface={single ? surface : undefined}
    >
      <header className="studio-bar" aria-label="Studio">
        {/* A breadcrumb: the system, then the change looked at, which opens
            the Changes drawer with its details, then what the subject is. */}
        <div className="studio-bar-identity">
          <h1 className="studio-title" title={title}>
            {title}
          </h1>
          {/* A project with nothing designed has no subject to label yet. */}
          {!welcome && (
            <>
              <span className="studio-crumb" aria-hidden="true">
                /
              </span>
              {/* The change's short title gives way first; the count of
                  what it changes stays whole after it. */}
              <Button
                ref={workstreamsButton}
                variant="ghost"
                className="studio-workstreams"
                aria-label={switcher.name}
                aria-expanded={drawer === "workstreams"}
                aria-controls={drawer === "workstreams" ? workstreamsId : undefined}
                title={switcher.title}
                onClick={(event) => (drawer === "workstreams" ? closeDrawer() : openDrawer("workstreams", event.currentTarget))}
              >
                <span className="studio-workstreams-label">{switcher.label}</span>
                {switcher.count !== undefined && <span className="studio-workstreams-count">· {switcher.count}</span>}
                <span className="studio-workstreams-chevron" aria-hidden="true">
                  ▾
                </span>
              </Button>
              <Badge className="studio-subject" variant={badge.tone === "neutral" ? "outline" : badge.tone} title={badge.detail}>
                {badge.label}
              </Badge>
            </>
          )}
        </div>
        {!welcome && (
          <div className="studio-views">
            <ViewTabs view={view} splitOn={splitOn} onSelect={selectView} />
            {!single && !railMaximized && (
              <Button
                className="studio-split"
                variant="ghost"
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
          <StatusText id={statusId} current={shownStatus} onShowDecisions={() => showDecisions(undefined)} />
          <PrimaryButton
            action={action}
            current={current}
            describedBy={statusId}
            busy={pressing.has(subjectId)}
            quiet={pending.length > 0 && landsOrAgrees(action)}
            onPress={pressable(action) ? pressBar : undefined}
          />
          {menu !== undefined && <div className="studio-bar-menu">{menu}</div>}
        </div>
      </header>

      <div className="studio-body">
        <main className="studio-stage" ref={stageRef} aria-label="Design" hidden={single && surface !== "design"}>
          {drawer === "workstreams" && (
            <div id={workstreamsId} className="studio-drawer-slot">
              <Workstreams
                subject={subject}
                showChanges={opened?.part === "changes"}
                onClose={closeDrawer}
                onOpenChange={
                  onOpenChange === undefined
                    ? undefined
                    : (changeId) => {
                        setOpened(null);
                        onOpenChange(changeId);
                      }
                }
                newChange={newChange}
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
                onRefresh={onRefreshEvidence}
                onAskArchitect={onAskArchitect}
                checking={checking}
                onReadRun={onReadRun}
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
          {/* What the drawers lie over: on a phone it scrolls as one, under
              drawers that stay where they open. */}
          <div className="studio-stage-content">
          {refused !== null && refused.subjectId === subjectId && (
            <p className="studio-change-error studio-bar-refused" role="alert">
              That did not go through: {refused.message}
            </p>
          )}
          {confirmShown && confirming !== null && (
            <PendingConfirm
              pending={pending}
              consequence={
                action.kind === "agree_and_build" || action.kind === "agree_without_review"
                  ? "Agreeing now builds the design as it is; the change comes in a later revision."
                  : "Merging now lands this build as it is; the change comes in a later revision."
              }
              goAhead={
                action.kind === "agree_and_build" || action.kind === "agree_without_review"
                  ? "Agree as it is"
                  : "Review the merge"
              }
              onGoAhead={() => runBar(action, confirming.button)}
              onWait={() => {
                setConfirming(null);
                if (confirming.button.isConnected) {
                  confirming.button.focus();
                }
              }}
            />
          )}
          <StageNotices
            key={subjectId}
            subject={subject}
            current={current}
            onTryLive={(button) => openDrawer("live", button)}
            onShowEvidence={(button) => openDrawer("evidence", button)}
            pending={pending}
            revision={{ onReview: onReviewRevision, onAdopt: onAdoptRevision, onDecline: onDeclineRevision }}
            build={{ onStartBuild, onStartWorkers, onAskArchitect }}
          />
          {welcome ? (
            <Welcome onStartChange={onStartChange} progress={draftProgress(subject)} />
          ) : (
            <div className="studio-panes">
              {/* Every view shown so far stays on the page, hidden when not
                  shown; a new subject starts them afresh. */}
              {VIEW_TITLES.filter(([name]) => panes.includes(name) || places.visited.has(name)).map(([name]) => (
                <ViewPane
                  // Keyed by the kind of subject too (a change, or a proposal
                  // of it), so that what is written on the change is not shown
                  // on its proposal; a revision saved in the background keeps
                  // what is being written.
                  key={subjectId + "/" + subject.studio.subject_kind + "/" + name}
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
                  jumps={places.jumps}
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
                  onDismissFinding={onDismissFinding}
                  onAskArchitect={askAboutChange}
                  onShowChange={(button) => openDrawer("workstreams", button, "changes")}
                  decisionsRequest={decisionsAsked.subjectKey === askedOn ? decisionsAsked.request : NO_REQUEST}
                  asked={asked.subjectKey === askedOn ? asked.steps : NO_STEPS}
                  onAsked={recordAsked}
                  onSaveLayout={onSaveLayout}
                  onExportSvg={onExportSvg}
                  onWriteBaselineLayout={onWriteBaselineLayout}
                />
              ))}
            </div>
          )}
          </div>
        </main>
        <aside id={railId} className="studio-rail" aria-label="Team" hidden={single && surface === "design"}>
          {/* The rail's edge hides it to its strip and shows it again, where
              the rail can be collapsed: not on one surface at a time, and not
              while maximized, when the conversation's own control gives the
              stage back. It stays the same button whether the rail is open
              or collapsed, so that it keeps the keyboard. */}
          {!single && !railMaximized && (
            <button
              type="button"
              className="studio-rail-toggle"
              ref={railToggle}
              aria-expanded={railOpen}
              aria-controls={railId}
              aria-label={railOpen ? "Hide the team panel" : "Show the team panel"}
              title={railOpen ? "Hide the team panel" : "Show the team panel"}
              onClick={() => setRailOpen((open) => !open)}
            >
              <span aria-hidden="true">{railOpen ? "›" : "‹"}</span>
            </button>
          )}
          {single || railOpen || railMaximized ? (
            <>
              {rail !== undefined && !(single && surface === "terminals") && (
                <div className="studio-rail-conversation">{rail}</div>
              )}
              <TeamPanel
                subject={subject}
                terminalsOnly={single && surface === "terminals"}
                onOpenTerminal={onOpenTerminal}
                terminalOpen={terminalOpen}
                onShowReview={showDecisions}
              />
            </>
          ) : (
            <TeamStrip
              roles={subject.team.roles}
              onOpen={() => {
                // The strip goes away with the press: the keyboard moves
                // to the rail's edge, which now hides the open rail.
                setRailOpen(true);
                railToggle.current?.focus();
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
              {surfaceLabel(name, teamSize(subject.team), rail !== undefined)}
            </button>
          ))}
        </nav>
      )}
    </div>
  );
}

// NO_STEPS holds no asked change, for a subject whose own are not known yet.
const NO_STEPS: AskedSteps = new Map();

// NO_REQUEST is no request for what awaits the user's decision, as a
// subject starts.
const NO_REQUEST: DecisionsRequest = { nonce: 0 };

// landsOrAgrees reports whether a bar action agrees to the design or lands
// its build: the actions that go ahead without a change still asked for.
function landsOrAgrees(action: PrimaryAction): boolean {
  switch (action.kind) {
    case "agree_and_build":
    case "agree_without_review":
    case "approve_and_merge":
    case "merge":
      return true;
    default:
      return false;
  }
}

// surfaceLabel names a small-screen surface; the team's says how many agents
// it has and, when the conversation with the Architect heads it (chat), says
// so, since the conversation has no surface of its own.
function surfaceLabel(surface: StudioSurface, team: number, chat: boolean): string {
  switch (surface) {
    case "design":
      return "Design";
    case "team":
      return (chat ? "Chat & team (" : "Team (") + team + ")";
    case "terminals":
      return "Terminals";
  }
}


// freshPlaces is where the views of a subject stand before the user moves:
// the first flow and document, nothing walked, selected or previewed, and
// no view shown yet.
function freshPlaces(subjectId: string): ViewPlaces {
  return { subjectId, walk: null, selectedKey: null, jumps: 0, preview: null, visited: new Set() };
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
