// The workspace uses one viewer for proposal, flow, and project diagrams.
import React, { useEffect, useRef, useState } from "react";
import { ModelViewer, type ModelViewerHandle, type ModelViewerProps } from "@goadesign/model-viewer";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { Outcome } from "../transport";
import type { Operations, StudioSnapshot } from "../types";
import { Button } from "./primitives";
import { WorkspaceLink } from "./workspace-bar";

type ExportView = Operations["export_agreed_design_view"];

// AgreedDiagramExport renders the chosen view from the recorded agreement.
export type AgreedDiagramExport = (input: ExportView["request"]) => Promise<Outcome<ExportView["result"]>>;

interface DesignDiagramProps extends Pick<ModelViewerProps,
  "presentation" | "highlightedKeys" | "dimUnhighlighted" | "diffMarks" | "proposed"> {
  scope: string;
  viewKey: string;
  embedded?: boolean;
  headerControls?: React.ReactNode;
  snapshot: Pick<StudioSnapshot, "model_json" | "service_contracts" | "subject_kind" | "change_id" | "request_revision">;
  exportAgreed?: AgreedDiagramExport;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  selection?: { key?: string; onChange: (key?: string) => void };
  arrangement?: { saved: string; editing?: boolean; onChange?: (viewKey: string, layoutJson: string) => void };
}

// DesignDiagram fits the named scope on entry and keeps its chosen form as
// the person pans, zooms, or selects a part of the design.
export function DesignDiagram(props: DesignDiagramProps) {
  return <FittedDiagram key={JSON.stringify([props.snapshot.request_revision, props.viewKey, props.presentation, props.arrangement?.editing])}
    {...props} />;
}

function FittedDiagram({
  scope, embedded = false, headerControls, snapshot, address, onNavigate, selection, arrangement, exportAgreed, ...props
}: DesignDiagramProps) {
  const host = useRef<HTMLDivElement | null>(null);
  const viewer = useRef<ModelViewerHandle | null>(null);
  const [mode, setMode] = useState<"fit" | "compact" | "details">(
    arrangement?.editing ? "details" : embedded ? "compact" : "fit",
  );
  const [ready, setReady] = useState(false);
  const [smallNames, setSmallNames] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [previewKey, setPreviewKey] = useState<string>();
  const selectedKey = selection === undefined ? previewKey : selection.key;
  const select = selection === undefined ? setPreviewKey : selection.onChange;
  const record = selectedKey === undefined ? undefined : selectionRecord(snapshot.model_json, selectedKey);
  const service = selectedKey === undefined ? undefined : snapshot.service_contracts.find((item) => item.container_key === selectedKey);
  const sequence = props.presentation === "sequence";
  const compact = mode === "compact";
  const useArrangement = !sequence && !compact && arrangement !== undefined;
  const captureArrangement = useArrangement ? arrangement.onChange : undefined;

  useEffect(() => {
    const stage = host.current;
    if (stage === null) return;
    let opening = true;
    const measure = () => {
      const diagram = viewer.current;
      if (diagram === null || stage.querySelector(".mdl-zoom") === null) return;
      if (opening) {
        opening = false;
        if (mode !== "details") diagram.fit();
        if (mode === "fit" && !sequence && diagramNamesBelow(stage, 7.5)) {
          setMode("compact");
          return;
        }
        setReady(true);
        if (!compact && !sequence) observer.disconnect();
      }
      if (compact || sequence) setSmallNames(diagramNamesBelow(stage, 3.5));
    };
    const observer = new MutationObserver(measure);
    observer.observe(stage, { subtree: true, childList: true, attributes: true, attributeFilter: ["transform"] });
    measure();
    return () => observer.disconnect();
  }, [mode, sequence, snapshot.model_json]);

  async function download() {
    setExportError(null);
    setExporting(true);
    try {
      let svg: string | undefined;
      if (snapshot.subject_kind === "confirmed") {
        if (exportAgreed === undefined || snapshot.change_id === undefined || snapshot.request_revision === undefined) {
          throw new Error("the agreed design has no export address");
        }
        const exported = await exportAgreed({
          change_id: snapshot.change_id, request_revision: snapshot.request_revision,
          view_key: props.viewKey, presentation: sequence ? "sequence" : "spatial",
        });
        if (!exported.ok) {
          setExportError(exported.message);
          return;
        }
        svg = exported.result.svg;
      } else {
        svg = viewer.current?.exportSVG();
      }
      if (svg === undefined) throw new Error("the diagram has not finished opening");
      const blob = new Blob([svg], { type: "image/svg+xml" });
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = "highbay-diagram.svg";
      link.click();
      window.setTimeout(() => URL.revokeObjectURL(url), 0);
    } catch {
      setExportError("The diagram could not be downloaded. Try again.");
    } finally {
      setExporting(false);
    }
  }

  return (
    <figure className="ui-design-diagram" aria-label={scope}>
      {embedded ? null : (
        <>
          <figcaption>{scope}</figcaption>
          <div className="workspace-actions">
            {headerControls}
            {mode === "fit" || sequence || arrangement?.editing ? null : (
              <Button variant="ghost" aria-pressed={mode === "details"} onClick={() => {
                setReady(false);
                setMode(compact ? "details" : "compact");
              }}>Full details</Button>
            )}
            <Button variant="ghost" disabled={!ready || exporting} onClick={() => void download()}>
              {exporting ? "Preparing SVG…" : "Download SVG"}
            </Button>
          </div>
        </>
      )}
      {(compact || sequence) && smallNames && record === undefined && service === undefined ? <p>Zoom or select to read names</p> : null}
      <div className="ui-design-diagram-stage" ref={host}>
        <ModelViewer {...props} modelJson={snapshot.model_json} key={mode} ref={viewer} icons={false} nameOnly={compact}
          selectedKey={selectedKey ?? null} onSelect={(key) => select(key ?? undefined)}
          minimumTextSize={compact || sequence ? 3.5 : undefined} minimumMarkedStrokeWidth={1.5}
          layoutJson={useArrangement ? arrangement.saved : undefined}
          onSaveLayout={captureArrangement === undefined ? undefined : (view, layout) => {
            captureArrangement(view, JSON.stringify(layout));
          }} />
      </div>
      {exportError === null ? null : <p role="alert">{exportError}</p>}
      {selectedKey === undefined || (record === undefined && service === undefined) ? null : (
        <DiagramSelection itemKey={selectedKey} record={record} service={service} contracts={snapshot.service_contracts}
          address={address} onNavigate={onNavigate} onClear={() => select(undefined)} />
      )}
    </figure>
  );
}

// DiagramSelection shows the same evaluated facts while keeping the diagram in view.
function DiagramSelection({ itemKey, record, service, contracts, address, onNavigate, onClear }: {
  itemKey: string;
  record: ReturnType<typeof selectionRecord>;
  service: StudioSnapshot["service_contracts"][number] | undefined;
  contracts: StudioSnapshot["service_contracts"];
  address: DesignDiagramProps["address"];
  onNavigate: DesignDiagramProps["onNavigate"];
  onClear: () => void;
}) {
  const title = service?.title ?? record?.name ?? record?.description ?? itemKey;
  const description = service?.description ?? (record?.name === undefined ? undefined : record.description);
  const callers = contracts.flatMap((item) => item.methods.filter((method) =>
    method.callers.some((caller) => caller.relationship_key === itemKey)).map((method) => ({ item, method })));
  return <section className="ui-diagram-selection" aria-label="Selected diagram item">
    <div className="workspace-actions">
      <h3>{title}</h3>
      <Button variant="ghost" onClick={onClear}>Clear selection</Button>
    </div>
    {record?.technology === undefined ? null : <p>{record.technology}</p>}
    {description === undefined ? null : <p>{description}</p>}
    {service === undefined ? null : (
      <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })} onNavigate={onNavigate}>Open in Contracts</WorkspaceLink>
    )}
    {callers.map(({ item, method }) => <WorkspaceLink key={`${item.service_key}/${method.exposure_key}`}
      address={address({ kind: "contracts", serviceKey: item.service_key, exposure: method.exposure_key })}
      onNavigate={onNavigate}>{item.title} · {method.name}</WorkspaceLink>)}
  </section>;
}

// selectionRecord reads the named item in the same Model document the viewer drew.
function selectionRecord(json: string, key: string) {
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return undefined;
  }
  if (!isRecord(design) || !isRecord(design.model)) return undefined;
  const pending = [design.model];
  while (pending.length > 0) {
    const item = pending.pop();
    if (item === undefined) break;
    if ((item.key ?? item.id) === key) return {
      name: typeof item.name === "string" ? item.name : undefined,
      description: typeof item.description === "string" ? item.description : undefined,
      technology: typeof item.technology === "string" ? item.technology : undefined,
    };
    for (const kind of ["people", "softwareSystems", "containers", "components", "relationships"]) {
      const records = item[kind];
      if (Array.isArray(records)) for (const record of records) if (isRecord(record)) pending.push(record);
    }
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

// diagramNamesBelow measures the actual text after Model has fitted the SVG.
function diagramNamesBelow(stage: HTMLElement, size: number): boolean {
  const labels = stage.querySelectorAll<SVGTextElement>('g.node text[data-field="name"]');
  return Array.from(labels).some((label) => {
    const glyph = label.querySelector("tspan") ?? label;
    const transform = glyph.getScreenCTM();
    return transform !== null && Number.parseFloat(getComputedStyle(glyph).fontSize) * Math.hypot(transform.c, transform.d) < size;
  });
}
