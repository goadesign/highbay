// system-view.tsx renders the System (C4) view of the Studio: the diagram of
// the design's system, drawn by the model viewer from the model the server
// generated, with the view picker, "Reset layout" and "Export SVG". The user
// arranges the diagram by dragging; each arrangement is handed to the page,
// which saves it. Selecting a service or a relationship opens a sheet over
// the right side of the diagram that says what the design holds for it.
// Under the diagram the services are also listed as text, for the keyboard
// and for screen readers; a service of the list opens the same sheet.

import React, { useMemo, useRef, useState } from "react";
import type { StudioSnapshotResult } from "../types";
import { Button } from "../components/shadcn";
import { ModelViewer, type ModelViewerHandle, type ViewLayout } from "../vendor/model-viewer/model-viewer.js";
import { ContractSheet } from "./contract-sheet";
import { SystemOutline } from "./studio-outlines";
import { defaultView, modelViews } from "./system-model";

// SystemViewProps gives the view the snapshot to draw and what to do with a
// new arrangement or an exported diagram.
export interface SystemViewProps {
  studio: StudioSnapshotResult;
  // onSaveLayout receives the key of the view and its arrangement as JSON
  // text, each time the user changes it.
  onSaveLayout?: (viewKey: string, viewLayoutJson: string) => void;
  // onExportSvg receives the key of the view and its diagram as SVG text.
  onExportSvg?: (viewKey: string, svg: string) => void;
}

// Selection is what the sheet shows: the key of the selected element or
// relationship, and the button of the list it was opened from. opener is
// null when the user selected it on the diagram.
interface Selection {
  readonly key: string;
  readonly opener: HTMLElement | null;
}

// SystemView renders the diagram of one view of the design's system.
export function SystemView({ studio, onSaveLayout, onExportSvg }: SystemViewProps) {
  const views = useMemo(() => modelViews(studio.model_json), [studio.model_json]);
  const [chosen, setChosen] = useState<string | undefined>(undefined);
  const [selection, setSelection] = useState<Selection | null>(null);
  const [problem, setProblem] = useState<string | undefined>(undefined);
  const viewer = useRef<ModelViewerHandle>(null);
  const diagram = useRef<HTMLDivElement>(null);
  const viewKey = views.some((view) => view.key === chosen) ? chosen : defaultView(views);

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

  // closeSheet clears the selection and gives the keyboard back to where
  // the sheet was opened from: the button of the list, or the diagram.
  const closeSheet = () => {
    const back = selection?.opener ?? diagram.current?.firstElementChild;
    setSelection(null);
    if (back instanceof HTMLElement) {
      back.focus();
    }
  };

  return (
    <div className="studio-system">
      <div className="studio-system-main">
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
        </div>
        {problem !== undefined && (
          <p className="studio-system-problem" role="alert">
            The diagram cannot be exported as arranged: {problem}
          </p>
        )}
        <div className="studio-system-stage">
          <div className="studio-system-viewer" data-view-key={viewKey} ref={diagram}>
            <ModelViewer
              ref={viewer}
              modelJson={studio.model_json}
              layoutJson={studio.layout_json === "" ? undefined : studio.layout_json}
              viewKey={viewKey}
              // The page's policy allows no image from another site.
              icons={false}
              selectedKey={selection?.key ?? null}
              onSelect={(key: string | null) => setSelection(key === null ? null : { key, opener: null })}
              onSaveLayout={(key: string, layout: ViewLayout) => onSaveLayout?.(key, JSON.stringify(layout))}
            />
          </div>
          {selection !== null && (
            <ContractSheet
              studio={studio}
              selectedKey={selection.key}
              takeKeyboard={selection.opener !== null}
              onClose={closeSheet}
            />
          )}
        </div>
      </div>
      <details className="studio-system-list">
        <summary>Services as a list</summary>
        <SystemOutline studio={studio} onOpen={(key, opener) => setSelection({ key, opener })} />
      </details>
    </div>
  );
}
