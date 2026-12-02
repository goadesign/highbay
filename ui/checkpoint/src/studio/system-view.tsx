// system-view.tsx renders the System (C4) view of the Studio: the diagram of
// the design's system, drawn by the model viewer from the model the server
// generated, with the view picker, "Reset layout" and "Export SVG". The user
// arranges the diagram by dragging; each arrangement is handed to the page,
// which saves it. Selecting a service or a relationship opens a sheet over
// the right side of the diagram that says what the design holds for it.
// Under the diagram the services are also listed as text, for the keyboard
// and for screen readers; a service of the list opens the same sheet. While
// the user considers an option of a decision, the diagram previews its
// changes: what it adds drawn as proposals, what it changes or removes
// marked.

import React, { useEffect, useMemo, useRef, useState } from "react";
import type { StudioDecisionOptionItem, StudioSnapshotResult } from "../types";
import { Button } from "../components/shadcn";
import { type Badge, ModelViewer, type ModelViewerHandle, type ViewLayout } from "../vendor/model-viewer/model-viewer.js";
import { diagramMarks, removedFromSystem } from "./change-marks";
import { RemovedLine } from "./removed-line";
import { ContractSheet } from "./contract-sheet";
import type { StudioGesture } from "./gestures";
import { deltaText } from "./decisions";
import { optionPreview } from "./option-preview";
import type { StudioPlace } from "./doc-refs";
import { SystemOutline } from "./studio-outlines";
import { defaultView, modelViews, viewsDrawing } from "./system-model";

// NARROW_VIEWER is the width, in pixels, under which the viewer at its
// readable zoom shows little more than a corner of a system's diagram, as
// on a phone.
const NARROW_VIEWER = 600;

// QUIET_MS is how long the drawing of a view stays unchanged before the
// view counts as laid out, and FIT_WITHIN_MS how long after a view is given
// it may still be shown whole, in milliseconds.
const QUIET_MS = 300;
const FIT_WITHIN_MS = 10000;

// SystemViewProps gives the view the snapshot to draw, what is selected, and
// what to do with a selection, a new arrangement or an exported diagram.
export interface SystemViewProps {
  studio: StudioSnapshotResult;
  // selectedKey is the key of the selected element or relationship, null
  // when nothing is. The sheet shows what the design says of it.
  selectedKey: string | null;
  // jumps counts the selections asked from outside the diagram; each one
  // turns the view to one that draws what is selected.
  jumps: number;
  // onSelect receives the key the user selects, null when the user clears
  // the selection.
  onSelect: (key: string | null) => void;
  // onGo receives a place in another view the user asks for from the sheet.
  onGo: (place: StudioPlace) => void;
  // preview is the option of a decision whose changes the diagram shows, or
  // null. held is true when the user asked to keep it: the view then offers
  // to stop it with onStopPreview.
  preview: { option: StudioDecisionOptionItem; held: boolean } | null;
  onStopPreview: () => void;
  // onGesture sends the Architect the user's question about a service or a
  // relationship, asked from the sheet.
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
  // onSaveLayout receives the key of the view and its arrangement as JSON
  // text, each time the user changes it.
  onSaveLayout?: (viewKey: string, viewLayoutJson: string) => void;
  // onExportSvg receives the key of the view and its diagram as SVG text.
  onExportSvg?: (viewKey: string, svg: string) => void;
  // highlighted lists the elements and relationships to emphasize, by key:
  // those of the steps happening in the walk under way.
  highlighted: ReadonlySet<string>;
  // marks holds the badge of each element, by key: where each service's
  // slice of the build stands while the change is built.
  marks: ReadonlyMap<string, Badge>;
  // beside is true while the view shows beside another (Split): the
  // diagram is then an overview of the system next to the flow.
  beside: boolean;
  // onWriteBaselineLayout writes the arrangement of the repository's
  // diagram to diagram/layout.json. The view offers it for the design in the
  // repository while that arrangement is not written. When it returns a
  // promise the view says it is writing until it settles, and says the
  // reason when it is rejected.
  onWriteBaselineLayout?: () => Promise<void> | void;
}

// SystemView renders the diagram of one view of the design's system.
export function SystemView({
  studio,
  selectedKey,
  jumps,
  onSelect,
  onGo,
  preview,
  onStopPreview,
  onSaveLayout,
  onExportSvg,
  highlighted,
  beside,
  marks,
  onWriteBaselineLayout,
  onGesture,
}: SystemViewProps) {
  const badges = useMemo(() => Object.fromEntries(marks), [marks]);
  const views = useMemo(() => modelViews(studio.model_json), [studio.model_json]);
  const previewOption = preview?.option;
  const drawn = useMemo(
    () => (previewOption === undefined ? undefined : optionPreview(studio, previewOption.deltas)),
    [studio, previewOption]
  );
  // changed marks what the change on screen adds, changes or removes on the
  // diagram; a previewed option shows its own marks instead.
  const changed = useMemo(() => diagramMarks(studio), [studio]);
  const [chosen, setChosen] = useState<string | undefined>(undefined);
  // onDiagram is the key the user selected on the diagram itself. A
  // selection made anywhere else (the list under the diagram, a reference
  // in a document) moves the keyboard to the sheet; one made on the diagram
  // leaves it there, where the arrow keys move on to the next element.
  const [onDiagram, setOnDiagram] = useState<string | null>(null);
  // opener is the button of the list the sheet was opened from, to give the
  // keyboard back to when the sheet closes.
  const opener = useRef<HTMLElement | null>(null);
  const [problem, setProblem] = useState<string | undefined>(undefined);
  // writing is true while the arrangement is being written; unwritten is
  // why the last attempt failed.
  const [writing, setWriting] = useState(false);
  const [unwritten, setUnwritten] = useState<string | undefined>(undefined);
  const viewer = useRef<ModelViewerHandle>(null);
  const diagram = useRef<HTMLDivElement>(null);
  const viewKey = views.some((view) => view.key === chosen) ? chosen : defaultView(views);
  // A selection made elsewhere (a reference, Show what changed on the
  // diagram) may name an element the view on screen does not draw: the
  // view turns to the first one that does. Only a new selection or jump
  // turns it; the user may then pick a view that does not draw it.
  const shownView = useRef(viewKey);
  shownView.current = viewKey;
  useEffect(() => {
    if (selectedKey === null || shownView.current === undefined) {
      return;
    }
    const drawing = viewsDrawing(studio.model_json, selectedKey);
    if (drawing.length > 0 && !drawing.includes(shownView.current)) {
      setChosen(drawing[0]);
    }
  }, [selectedKey, jumps, studio.model_json]);
  // A view is first shown whole, however small, on a viewer too narrow for
  // its readable zoom to show more than a corner of it, beside another view
  // (an overview of the system next to the flow), and when the change on
  // screen marks what the view draws, so that every mark is in sight; the
  // user zooms in from there. The viewer lays a view out some time
  // after it is given and then fits it at no less than a readable zoom, and
  // says nothing when it is done: the view is shown whole once the drawing
  // has stopped changing for QUIET_MS, unless the user moved or zoomed it
  // first, and not at all after FIT_WITHIN_MS.
  const marked = viewKey !== undefined && Object.keys(changed).some((key) => viewsDrawing(studio.model_json, key).includes(viewKey));
  useEffect(() => {
    const box = diagram.current;
    if (box === null || !(marked || beside || box.clientWidth < NARROW_VIEWER)) {
      return;
    }
    let quiet = 0;
    const stop = () => {
      observer.disconnect();
      window.clearTimeout(quiet);
      window.clearTimeout(giveUp);
      for (const type of ["pointerdown", "wheel", "keydown"]) {
        box.removeEventListener(type, stop);
      }
    };
    const fitWhenQuiet = () => {
      window.clearTimeout(quiet);
      quiet = window.setTimeout(() => {
        if (box.querySelector("g.node") !== null) {
          stop();
          viewer.current?.fit();
        }
      }, QUIET_MS);
    };
    const observer = new MutationObserver(fitWhenQuiet);
    observer.observe(box, { subtree: true, childList: true, attributes: true });
    const giveUp = window.setTimeout(stop, FIT_WITHIN_MS);
    for (const type of ["pointerdown", "wheel", "keydown"]) {
      box.addEventListener(type, stop);
    }
    fitWhenQuiet();
    return stop;
  }, [viewKey, marked, beside]);

  if (viewKey === undefined) {
    // No diagram yet: the list says why.
    return <SystemOutline studio={studio} />;
  }

  // exportSvg hands the page the diagram. The viewer refuses to export an
  // arrangement that breaks the rules of a saved diagram, and says why.
  const exportSvg = () => {
    try {
      const svg = viewer.current?.exportSVG();
      if (svg !== undefined) {
        setProblem(undefined);
        onExportSvg?.(viewKey, svg);
      }
    } catch (failure) {
      setProblem(failure instanceof Error ? failure.message : String(failure));
    }
  };

  // writeLayout writes the arrangement of the repository's diagram.
  const writeLayout = async () => {
    setWriting(true);
    setUnwritten(undefined);
    try {
      await onWriteBaselineLayout?.();
    } catch (failure) {
      setUnwritten(failure instanceof Error ? failure.message : String(failure));
    } finally {
      setWriting(false);
    }
  };
  const offerWrite =
    onWriteBaselineLayout !== undefined && studio.subject_kind === "repository_head" && studio.baseline_layout_dirty;

  // closeSheet clears the selection and gives the keyboard back to where
  // the sheet was opened from: the button of the list while it shows, or
  // the diagram.
  const closeSheet = () => {
    const back = opener.current?.checkVisibility() === true ? opener.current : diagram.current?.firstElementChild;
    opener.current = null;
    onSelect(null);
    if (back instanceof HTMLElement) {
      back.focus();
    }
  };

  return (
    <div className="studio-system">
      <div className="studio-system-main">
        {/* What the change removed from the system is not drawn: it is
            named here. */}
        <RemovedLine items={removedFromSystem(studio)} />
        <div className="studio-system-bar">
          {views.length > 1 ? (
            <label className="studio-system-picker">
              View
              <select className="highbay-input" value={viewKey} onChange={(event) => setChosen(event.target.value)}>
                {views.map((view) => (
                  <option key={view.key} value={view.key}>
                    {view.title}
                  </option>
                ))}
              </select>
            </label>
          ) : (
            <span className="studio-system-picker">{views[0].title}</span>
          )}
          <Button className="studio-system-reset" onClick={() => void viewer.current?.resetLayout()}>
            Reset layout
          </Button>
          <Button className="studio-system-export" onClick={exportSvg}>
            Export SVG
          </Button>
          {offerWrite && (
            <Button className="studio-system-write" disabled={writing} onClick={() => void writeLayout()}>
              {writing ? "Writing the layout…" : "Write layout to diagram/layout.json"}
            </Button>
          )}
        </div>
        {unwritten !== undefined && (
          <p className="studio-system-problem" role="alert">
            The layout was not written: {unwritten}
          </p>
        )}
        {problem !== undefined && (
          <p className="studio-system-problem" role="alert">
            The diagram cannot be exported as arranged: {problem}
          </p>
        )}
        {/* Said again to a screen reader whenever the option changes. */}
        <div className="studio-system-preview" role="status">
          {preview !== null && drawn !== undefined && (
            <>
              <span>
                Showing <q>{preview.option.label}</q> on the diagram: dashed is proposed.
                {drawn.unshown.length > 0 && " Not drawn: " + drawn.unshown.map((delta) => deltaText(delta)).join(" · ") + "."}
              </span>
              {preview.held && (
                <Button className="studio-system-preview-stop" variant="ghost" onClick={onStopPreview}>
                  Stop showing
                </Button>
              )}
            </>
          )}
        </div>
        <div className="studio-system-stage">
          <div className="studio-system-viewer" data-view-key={viewKey} ref={diagram}>
            <ModelViewer
              ref={viewer}
              modelJson={studio.model_json}
              layoutJson={studio.layout_json === "" ? undefined : studio.layout_json}
              viewKey={viewKey}
              // The page's policy allows no image from another site.
              icons={false}
              proposed={drawn?.proposed}
              diffMarks={drawn?.diffMarks ?? changed}
              highlightedKeys={highlighted}
              badges={badges}
              selectedKey={selectedKey}
              onSelect={(key: string | null) => {
                opener.current = null;
                setOnDiagram(key);
                onSelect(key);
              }}
              onSaveLayout={(key: string, layout: ViewLayout) => onSaveLayout?.(key, JSON.stringify(layout))}
            />
          </div>
          {selectedKey !== null && (
            <ContractSheet
              studio={studio}
              selectedKey={selectedKey}
              takeKeyboard={selectedKey !== onDiagram}
              onClose={closeSheet}
              onGo={onGo}
              onGesture={onGesture}
            />
          )}
        </div>
      </div>
      <details className="studio-system-list">
        <summary>Services as a list</summary>
        <SystemOutline
          studio={studio}
          removed={false}
          onOpen={(key, button) => {
            opener.current = button;
            setOnDiagram(null);
            onSelect(key);
          }}
        />
      </details>
    </div>
  );
}
