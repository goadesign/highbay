// view-pane.tsx renders one view of the Studio stage (Flows, System (C4) or
// Design Doc) as a tab panel, and decides which previewed option of a
// decision the system's diagram may still show.

import React from "react";
import type { SkepticFindingItem, StudioDecisionItem, StudioDecisionOptionItem } from "../types";
import type { Badge as Mark } from "../vendor/model-viewer/model-viewer.js";
import type { StudioPlace } from "./doc-refs";
import { DesignDocView } from "./design-doc-view";
import { type AskedStep, type AskedSteps, FlowsView } from "./flows-view";
import type { StudioGesture } from "./gestures";
import type { DecisionsRequest } from "./needs-you";
import type { FlowWalk } from "./step-through";
import { type StudioView, VIEW_TITLES } from "./studio-bar";
import type { StudioSubject } from "./studio-model";
import { SystemView } from "./system-view";

// Preview is the option of a decision whose changes the system's diagram
// shows, named by the decision's key, the option's label and its changes as
// the snapshot held them. held is true when the user asked to keep it.
export interface Preview {
  readonly decisionKey: string;
  readonly optionLabel: string;
  readonly deltas: string;
  readonly held: boolean;
}

// ViewPane renders one view of the stage as a tab panel, hidden while the
// view is not shown. onScreen is whether the user sees it: shown, and on a
// screen that shows one surface at a time, on the Design surface shown.
export function ViewPane({
  view,
  shown,
  onScreen,
  subject,
  labelled,
  flowKey,
  onChooseFlow,
  walk,
  onWalk,
  highlighted,
  marks,
  selectedKey,
  jumps,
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
  onAskArchitect,
  onDismissFinding,
  onShowChange,
  decisionsRequest,
  asked,
  onAsked,
  onSaveLayout,
  onExportSvg,
  onWriteBaselineLayout,
}: {
  view: StudioView;
  shown: boolean;
  onScreen: boolean;
  subject: StudioSubject;
  labelled: boolean;
  flowKey: string | undefined;
  onChooseFlow: (flowKey: string) => void;
  walk: FlowWalk | null;
  onWalk: (walk: FlowWalk | null) => void;
  highlighted: ReadonlySet<string>;
  marks: ReadonlyMap<string, Mark>;
  selectedKey: string | null;
  // jumps counts the selections asked from outside the diagram.
  jumps: number;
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
  // onAskArchitect hands the Architect words about the change on screen.
  onAskArchitect?: (text: string) => Promise<void> | void;
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // onShowChange opens what the change on screen changes, from the button
  // the user pressed.
  onShowChange?: (button: HTMLElement) => void;
  // decisionsRequest is the user's latest request for what awaits their
  // decision; see FlowsViewProps.
  decisionsRequest: DecisionsRequest;
  asked: AskedSteps;
  onAsked: (key: string, entry: AskedStep | null) => void;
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
          onDismissFinding={onDismissFinding}
          asked={asked}
          onAsked={onAsked}
          onGo={onGo}
          onAskArchitect={onAskArchitect}
          onShowChange={onShowChange}
          decisionsRequest={decisionsRequest}
          onScreen={onScreen}
        />
      )}
      {view === "system" && (
        <SystemView
          studio={subject.studio}
          selectedKey={selectedKey}
          jumps={jumps}
          onSelect={onSelect}
          onGo={onGo}
          highlighted={highlighted}
          marks={marks}
          beside={labelled}
          preview={preview}
          onStopPreview={onStopPreview}
          onGesture={onGesture}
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

// shownPreview returns the option a preview shows while the subject still
// offers it: a flow of the snapshot still has the decision, as the Flows
// view shows it, and its option of that label has the same changes.
// Otherwise there is nothing to show.
export function shownPreview(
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
