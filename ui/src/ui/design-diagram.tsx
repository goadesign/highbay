// The workspace uses one viewer for proposal, flow, and project diagrams.
import React, { useEffect, useMemo, useRef, useState } from "react";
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
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  selection?: { key?: string; onChange: (key?: string) => void };
  arrangement?: { saved: string; editing?: boolean; onChange?: (viewKey: string, layoutJson: string) => void };
}

type RoleShape = "person" | "rounded" | "box" | "cylinder" | "pipe";
type DiffMarkKind = "added" | "changed" | "removed";

interface LegendRoleSpec {
  readonly tag: string;
  readonly label: string;
  readonly shape: RoleShape;
  readonly bg: string;
  readonly stroke: string;
}

interface LegendEdgeSpec {
  readonly tag: "Relationship" | "Async";
  readonly label: string;
  readonly stroke: string;
  readonly dashed: boolean;
}

interface LegendData {
  readonly roles: readonly LegendRoleSpec[];
  readonly edges: readonly LegendEdgeSpec[];
  readonly marks: readonly DiffMarkKind[];
}

// Legend role order and silhouettes mirror the DDD design-board palette.
const LEGEND_ROLES: readonly LegendRoleSpec[] = [
  { tag: "Person", label: "Person", shape: "person", bg: "var(--diagram-person-bg)", stroke: "var(--diagram-person-stroke)" },
  { tag: "Software System", label: "This system", shape: "rounded", bg: "var(--diagram-system-bg)", stroke: "var(--diagram-system-stroke)" },
  { tag: "Container", label: "Service", shape: "rounded", bg: "var(--diagram-service-bg)", stroke: "var(--diagram-service-stroke)" },
  { tag: "State store", label: "State store", shape: "cylinder", bg: "var(--diagram-store-bg)", stroke: "var(--diagram-store-stroke)" },
  { tag: "Event stream", label: "Event stream", shape: "pipe", bg: "var(--diagram-stream-bg)", stroke: "var(--diagram-stream-stroke)" },
  { tag: "External", label: "Outside system", shape: "box", bg: "var(--diagram-external-bg)", stroke: "var(--diagram-external-stroke)" },
];

const LEGEND_EDGES: readonly LegendEdgeSpec[] = [
  { tag: "Relationship", label: "Calls", stroke: "var(--diagram-rel-stroke)", dashed: false },
  { tag: "Async", label: "Publishes or subscribes", stroke: "var(--diagram-async-stroke)", dashed: true },
];

const ROLE_SILHOUETTES: Readonly<Record<RoleShape, string>> = {
  box: "M2 2H14V10H2Z",
  rounded: "M4 2H12Q14 2 14 4V8Q14 10 12 10H4Q2 10 2 8V4Q2 2 4 2Z",
  person: "M6 3A2 2 0 1 0 10 3A2 2 0 1 0 6 3M3 11Q3 7 8 7T13 11Z",
  cylinder: "M3 3Q8 0 13 3V9Q8 12 3 9Z M3 3Q8 6 13 3",
  pipe: "M3 2H12Q16 6 12 10H3Q0 6 3 2Z M12 2Q9 6 12 10",
};

const DIFF_MARK_META: readonly { readonly mark: DiffMarkKind; readonly label: string; readonly symbol: string }[] = [
  { mark: "added", label: "Added", symbol: "+" },
  { mark: "changed", label: "Changed", symbol: "~" },
  { mark: "removed", label: "Removed", symbol: "−" },
];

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
  const fullDiagram = !embedded && !sequence;
  const useArrangement = !sequence && !compact && arrangement !== undefined;
  const captureArrangement = useArrangement ? arrangement.onChange : undefined;
  const legend = useMemo(
    () => sequence ? undefined : diagramLegendData(snapshot.model_json, props.viewKey, props.diffMarks, embedded),
    [sequence, snapshot.model_json, props.viewKey, props.diffMarks, embedded],
  );
  const hasSelection = selectedKey !== undefined && (record !== undefined || service !== undefined);

  useEffect(() => {
    const stage = host.current;
    if (stage === null) return;
    let opening = true;
    const measure = () => {
      const diagram = viewer.current;
      if (diagram === null || stage.querySelector(".mdl-zoom") === null) return;
      if (opening) {
        opening = false;
        const drawing = stage.querySelector("svg g.zoom");
        if (drawing instanceof SVGGraphicsElement) {
          try {
            const box = drawing.getBBox();
            if (box.height > 0 && box.width > 0) {
              stage.style.setProperty("--diagram-aspect", String(box.width / box.height));
            }
          } catch {
            // Detached or headless SVG environments skip getBBox sizing.
          }
        }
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
        <div className="ui-diagram-head">
          <figcaption>{scope}</figcaption>
          <div className="workspace-actions">
            {headerControls}
            {sequence || arrangement?.editing ? null : (
              <Button variant="ghost" aria-pressed={!compact} onClick={() => {
                setReady(false);
                setMode(compact ? "details" : "compact");
              }}>Full details</Button>
            )}
            <Button variant="ghost" disabled={!ready || exporting} onClick={() => void download()}>
              {exporting ? "Preparing SVG…" : "Download SVG"}
            </Button>
          </div>
        </div>
      )}
      <div className="ui-diagram-canvas">
        <div
          className="ui-design-diagram-stage"
          ref={host}
          data-model-compact={compact ? "true" : undefined}
          data-embedded={embedded ? "true" : undefined}
          data-diagram-full={fullDiagram ? "true" : undefined}
          data-diagram-presentation={props.presentation}
        >
          <ModelViewer {...props} modelJson={snapshot.model_json} key={mode} ref={viewer} icons={false} nameOnly={compact}
            selectedKey={selectedKey ?? null} onSelect={(key) => select(key ?? undefined)}
            minimumTextSize={compact || sequence ? 3.5 : undefined} minimumMarkedStrokeWidth={1.5}
            layoutJson={useArrangement ? arrangement.saved : undefined}
            onSaveLayout={captureArrangement === undefined ? undefined : (view, layout) => {
              captureArrangement(view, JSON.stringify(layout));
            }} />
        </div>
        {!embedded && hasSelection ? (
          <DiagramSelection floating itemKey={selectedKey} record={record} service={service} contracts={snapshot.service_contracts} showSource={props.showSource}
            address={address} onNavigate={onNavigate} onClear={() => select(undefined)} />
        ) : null}
      </div>
      {legend !== undefined ? <DiagramLegend legend={legend} embedded={embedded} /> : null}
      {(compact || sequence) && smallNames && !hasSelection ? <p className="model-scale-hint">Zoom or select to read names</p> : null}
      {exportError === null ? null : <p role="alert">{exportError}</p>}
      {embedded && hasSelection ? (
        <DiagramSelection floating={false} itemKey={selectedKey} record={record} service={service} contracts={snapshot.service_contracts} showSource={props.showSource}
          address={address} onNavigate={onNavigate} onClear={() => select(undefined)} />
      ) : null}
    </figure>
  );
}

// DiagramLegend renders miniature C4 role, arrow, and diff swatches for only the
// visual types present in the currently displayed diagram view.
function DiagramLegend({ legend, embedded }: { legend: LegendData; embedded: boolean }) {
  if (legend.roles.length === 0 && legend.edges.length === 0 && legend.marks.length === 0) {
    return null;
  }
  return (
    <ul className="model-legend" aria-label="Diagram key" data-embedded={embedded ? "true" : undefined}>
      {legend.roles.map((role) => (
        <li key={role.tag}>
          <svg viewBox="0 0 16 12" width="16" height="12" aria-hidden="true">
            <path d={ROLE_SILHOUETTES[role.shape]} fill={role.bg} stroke={role.stroke} />
          </svg>
          {role.label}
        </li>
      ))}
      {legend.edges.map((edge) => (
        <li key={edge.tag}>
          <svg viewBox="0 0 20 12" width="20" height="12" aria-hidden="true">
            <path d="M1 6H15" fill="none" stroke={edge.stroke} strokeDasharray={edge.dashed ? "3 2" : undefined} />
            <path d="M15 3L19 6L15 9Z" fill={edge.stroke} stroke={edge.stroke} />
          </svg>
          {edge.label}
        </li>
      ))}
      {DIFF_MARK_META.filter(({ mark }) => legend.marks.includes(mark)).map(({ mark, label, symbol }) => (
        <li key={mark} data-model-mark={mark}>
          {embedded ? (
            <>
              <svg viewBox="0 0 16 12" width="16" height="12" aria-hidden="true">
                <path d="M1 1H15V11H1Z" fill="none" stroke="currentColor" strokeWidth="1.5"
                  strokeDasharray={mark === "changed" ? "4.5 2.25" : undefined} />
              </svg>
              {label}
            </>
          ) : `${symbol} ${label}`}
        </li>
      ))}
    </ul>
  );
}

// DiagramSelection shows the same evaluated facts while keeping the diagram in view.
function DiagramSelection({ floating, itemKey, record, service, contracts, showSource, address, onNavigate, onClear }: {
  floating: boolean;
  itemKey: string;
  record: ReturnType<typeof selectionRecord>;
  service: StudioSnapshot["service_contracts"][number] | undefined;
  contracts: StudioSnapshot["service_contracts"];
  showSource?: boolean;
  address: DesignDiagramProps["address"];
  onNavigate: DesignDiagramProps["onNavigate"];
  onClear: () => void;
}) {
  const title = service?.title ?? record?.name ?? record?.description ?? itemKey;
  const description = service?.description ?? (record?.name === undefined ? undefined : record.description);
  const callers = contracts.flatMap((item) => item.methods.filter((method) =>
    method.callers.some((caller) => caller.relationship_key === itemKey)).map((method) => ({ item, method })));
  return <section className="ui-diagram-selection" aria-label="Selected diagram item" data-floating={floating ? "true" : undefined}>
    <div className="workspace-actions">
      <h3>{title}</h3>
      <Button variant="ghost" onClick={onClear}>Clear selection</Button>
    </div>
    {record?.technology === undefined ? null : <p>{record.technology}</p>}
    {description === undefined ? null : <p>{description}</p>}
    {service === undefined ? null : (
      <div className="workspace-actions">
        <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })} onNavigate={onNavigate}>Open in Contracts</WorkspaceLink>
        {!showSource ? null : (
          <WorkspaceLink address={address({ kind: "source", declaration: { service: service.service_key } })}
            onNavigate={onNavigate}>Source</WorkspaceLink>
        )}
      </div>
    )}
    {callers.map(({ item, method }) => <WorkspaceLink key={`${item.service_key}/${method.exposure_key}`}
      address={address({ kind: "contracts", serviceKey: item.service_key, exposure: method.exposure_key })}
      onNavigate={onNavigate}>{item.title} · {method.name}</WorkspaceLink>)}
  </section>;
}

// diagramLegendData inspects the active Model view so the legend lists only the
// element kinds, relationship types, and diff marks actually visible on screen.
function diagramLegendData(
  json: string,
  viewKey: string,
  diffMarks: ModelViewerProps["diffMarks"],
  embedded: boolean,
): LegendData {
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return { roles: [], edges: [], marks: [] };
  }
  if (!isRecord(design) || !isRecord(design.model) || !isRecord(design.views)) {
    return { roles: [], edges: [], marks: [] };
  }
  const elementsByID = new Map<string, Record<string, unknown>>();
  const relationshipsByID = new Map<string, Record<string, unknown>>();
  const collectElement = (item: Record<string, unknown>) => {
    if (typeof item.id === "string") elementsByID.set(item.id, item);
    if (Array.isArray(item.relationships)) {
      for (const edge of item.relationships) {
        if (isRecord(edge) && typeof edge.id === "string") relationshipsByID.set(edge.id, edge);
      }
    }
  };
  if (Array.isArray(design.model.people)) {
    for (const person of design.model.people) if (isRecord(person)) collectElement(person);
  }
  if (Array.isArray(design.model.softwareSystems)) {
    for (const system of design.model.softwareSystems) {
      if (!isRecord(system)) continue;
      collectElement(system);
      if (Array.isArray(system.containers)) {
        for (const container of system.containers) {
          if (!isRecord(container)) continue;
          collectElement(container);
          if (Array.isArray(container.components)) {
            for (const component of container.components) if (isRecord(component)) collectElement(component);
          }
        }
      }
    }
  }
  let activeView: Record<string, unknown> | undefined;
  for (const list of Object.values(design.views)) {
    if (!Array.isArray(list)) continue;
    for (const entry of list) {
      if (isRecord(entry) && entry.key === viewKey) {
        activeView = entry;
        break;
      }
    }
    if (activeView !== undefined) break;
  }
  if (activeView === undefined) return { roles: [], edges: [], marks: [] };

  const roleSet = new Set(LEGEND_ROLES.map((role) => role.tag));
  const presentRoles = new Set<string>();
  const visibleKeys = new Set<string>();
  if (Array.isArray(activeView.elements)) {
    for (const ref of activeView.elements) {
      if (!isRecord(ref) || typeof ref.id !== "string") continue;
      const element = elementsByID.get(ref.id);
      if (element === undefined) continue;
      visibleKeys.add(typeof element.key === "string" && element.key !== "" ? element.key : ref.id);
      const tags = splitTags(element.tags);
      let matched: string | undefined;
      for (const tag of tags) if (roleSet.has(tag)) matched = tag;
      if (matched !== undefined) presentRoles.add(matched);
    }
  }
  const presentEdges = new Set<"Relationship" | "Async">();
  if (Array.isArray(activeView.relationships)) {
    for (const ref of activeView.relationships) {
      if (!isRecord(ref) || typeof ref.id !== "string") continue;
      const edge = relationshipsByID.get(ref.id);
      if (edge === undefined) continue;
      visibleKeys.add(typeof edge.key === "string" && edge.key !== "" ? edge.key : ref.id);
      const tags = splitTags(edge.tags);
      presentEdges.add(tags.includes("Async") ? "Async" : "Relationship");
    }
  }
  const presentMarks = new Set<DiffMarkKind>();
  if (diffMarks !== undefined) {
    for (const [key, mark] of Object.entries(diffMarks)) {
      if (visibleKeys.has(key) && (mark === "added" || mark === "changed" || mark === "removed")) {
        presentMarks.add(mark);
      }
    }
  }
  return {
    roles: LEGEND_ROLES.filter((role) => presentRoles.has(role.tag)),
    edges: embedded ? [] : LEGEND_EDGES.filter((edge) => presentEdges.has(edge.tag)),
    marks: DIFF_MARK_META.map(({ mark }) => mark).filter((mark) => presentMarks.has(mark)),
  };
}

function splitTags(value: unknown): string[] {
  if (typeof value !== "string" || value.trim() === "") return [];
  return value.split(",").map((part) => part.trim()).filter((part) => part !== "");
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
