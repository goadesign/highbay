// The workspace uses one viewer for proposal, flow, and project diagrams,
// paired with the DDD 4-corner collision-avoiding selection card and mobile sheet.
import React, { useEffect, useMemo, useRef, useState } from "react";
import { ModelViewer, type ModelViewerHandle, type ModelViewerProps } from "@goadesign/model-viewer";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { Outcome } from "../transport";
import type { Operations, StudioSnapshot } from "../types";
import { Icon } from "./icon";
import { Badge, Button, LinkButton } from "./primitives";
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
  snapshot: Pick<StudioSnapshot, "model_json" | "service_contracts" | "subject_kind" | "change_id" | "request_revision"> &
    Partial<Pick<StudioSnapshot, "flows" | "pulse_streams" | "design_docs" | "areas">>;
  exportAgreed?: AgreedDiagramExport;
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onAskSelection?: (subject: string) => void;
  selection?: { key?: string; onChange: (key?: string) => void };
  focusSelection?: { token: number; onReturnFocus?: () => boolean };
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

interface SelectionRecord {
  readonly kind: string;
  readonly name?: string;
  readonly description?: string;
  readonly technology?: string;
  readonly fromName?: string;
  readonly toName?: string;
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

const DIFF_MARK_META: readonly { readonly mark: DiffMarkKind; readonly label: string; readonly symbol: string; readonly variant: "success" | "warning" | "destructive" }[] = [
  { mark: "added", label: "Added", symbol: "+", variant: "success" },
  { mark: "changed", label: "Changed", symbol: "~", variant: "warning" },
  { mark: "removed", label: "Removed", symbol: "−", variant: "destructive" },
];

// DesignDiagram fits the named scope on entry and keeps its chosen form as
// the person pans, zooms, or selects a part of the design.
export function DesignDiagram(props: DesignDiagramProps) {
  return <FittedDiagram key={JSON.stringify([props.snapshot.request_revision, props.viewKey, props.presentation, props.arrangement?.editing])}
    {...props} />;
}

function FittedDiagram({
  scope, embedded = false, headerControls, snapshot, address, onNavigate, onAskSelection, selection, focusSelection, arrangement, exportAgreed, ...props
}: DesignDiagramProps) {
  const host = useRef<HTMLDivElement | null>(null);
  const viewer = useRef<ModelViewerHandle | null>(null);
  const cardSlot = useRef<HTMLDivElement | null>(null);
  const [mode, setMode] = useState<"fit" | "compact" | "details">(
    arrangement?.editing ? "details" : embedded ? "compact" : "fit",
  );
  const [ready, setReady] = useState(false);
  const [smallNames, setSmallNames] = useState(false);
  const [mobileSheetOpen, setMobileSheetOpen] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [previewKey, setPreviewKey] = useState<string>();
  const selectedKey = selection === undefined ? previewKey : selection.key;
  const select = selection === undefined ? setPreviewKey : selection.onChange;
  const record = selectedKey === undefined ? undefined : selectionRecord(snapshot.model_json, selectedKey, props.proposed);
  const service = selectedKey === undefined ? undefined : snapshot.service_contracts.find((item) => item.container_key === selectedKey);
  const stream = selectedKey === undefined ? undefined : snapshot.pulse_streams?.find((item) => item.key === selectedKey);
  const sequence = props.presentation === "sequence";
  const compact = mode === "compact";
  const fullDiagram = !embedded && !sequence;
  const useArrangement = !sequence && !compact && arrangement !== undefined;
  const captureArrangement = useArrangement ? arrangement.onChange : undefined;
  const legend = useMemo(
    () => sequence ? undefined : diagramLegendData(snapshot.model_json, props.viewKey, props.diffMarks, embedded, props.proposed),
    [sequence, snapshot.model_json, props.viewKey, props.diffMarks, embedded, props.proposed],
  );
  const hasSelection = selectedKey !== undefined && (record !== undefined || service !== undefined || stream !== undefined);
  const selectedDiffMark = selectedKey === undefined ? undefined : props.diffMarks?.[selectedKey];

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
      }
      if (compact || sequence) setSmallNames(diagramNamesBelow(stage, 3.5));
      if (!embedded && cardSlot.current !== null) {
        placeDiagramCard(cardSlot.current, stage);
      }
    };
    const observer = new MutationObserver(measure);
    observer.observe(stage, { subtree: true, childList: true, attributes: true, attributeFilter: ["transform", "class"] });
    measure();
    return () => observer.disconnect();
  }, [mode, sequence, snapshot.model_json, embedded, compact]);

  // Re-place the floating desktop card whenever selection changes or the viewport resizes.
  useEffect(() => {
    if (embedded || !hasSelection) return;
    const stage = host.current;
    const slot = cardSlot.current;
    if (stage === null || slot === null) return;
    const reposition = () => placeDiagramCard(slot, stage);
    reposition();
    const frame = window.requestAnimationFrame(reposition);
    let resizeObserver: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      resizeObserver = new ResizeObserver(reposition);
      resizeObserver.observe(stage);
      resizeObserver.observe(slot);
    }
    window.addEventListener("resize", reposition);
    return () => {
      window.cancelAnimationFrame(frame);
      resizeObserver?.disconnect();
      window.removeEventListener("resize", reposition);
    };
  }, [embedded, hasSelection, selectedKey]);

  async function resetArrangement() {
    if (viewer.current === null || resetting) return;
    setResetting(true);
    try {
      await viewer.current.resetLayout();
    } finally {
      setResetting(false);
    }
  }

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
    <figure className="ui-design-diagram" aria-label={scope} data-mobile-sheet-open={mobileSheetOpen ? "true" : undefined}>
      {embedded ? null : (
        <div className="ui-diagram-head">
          <figcaption>{scope}</figcaption>
          <div className="workspace-actions">
            {headerControls}
            {useArrangement && arrangement.editing ? (
              <Button variant="ghost" disabled={!ready || resetting} onClick={() => void resetArrangement()}>
                {resetting ? "Resetting…" : "Reset layout"}
              </Button>
            ) : null}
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
          <DiagramSelectionCard
            slotRef={cardSlot}
            floating
            itemKey={selectedKey}
            record={record}
            service={service}
            stream={stream}
            diffMark={selectedDiffMark}
            snapshot={snapshot}
            stageRef={host}
            showSource={props.showSource}
            address={address}
            onNavigate={onNavigate}
            onAskSelection={onAskSelection}
            focusSelection={focusSelection}
            onMobileSheetChange={setMobileSheetOpen}
            onClear={() => {
              setMobileSheetOpen(false);
              select(undefined);
            }}
          />
        ) : null}
      </div>
      {legend !== undefined ? <DiagramLegend legend={legend} embedded={embedded} /> : null}
      {(compact || sequence) && smallNames && !hasSelection ? <p className="model-scale-hint">Zoom or select to read names</p> : null}
      {exportError === null ? null : <p role="alert">{exportError}</p>}
      {embedded && hasSelection ? (
        <DiagramSelectionCard
          floating={false}
          itemKey={selectedKey}
          record={record}
          service={service}
          stream={stream}
          diffMark={selectedDiffMark}
          snapshot={snapshot}
          stageRef={host}
          showSource={props.showSource}
          address={address}
          onNavigate={onNavigate}
          onAskSelection={onAskSelection}
          focusSelection={focusSelection}
          onMobileSheetChange={setMobileSheetOpen}
          onClear={() => {
            setMobileSheetOpen(false);
            select(undefined);
          }}
        />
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

// DiagramSelectionCard implements DDD's collision-avoiding floating card on
// desktop (>900px) and selection shelf + sticky-header bottom sheet on mobile
// (<=900px), with Escape focus restoration and rich contextual domain links.
function DiagramSelectionCard({
  slotRef, floating, itemKey, record, service, stream, diffMark, snapshot, stageRef, showSource, address, onNavigate, onAskSelection,
  focusSelection, onMobileSheetChange, onClear,
}: {
  slotRef?: React.RefObject<HTMLDivElement | null>;
  floating: boolean;
  itemKey: string;
  record: SelectionRecord | undefined;
  service: StudioSnapshot["service_contracts"][number] | undefined;
  stream: NonNullable<StudioSnapshot["pulse_streams"]>[number] | undefined;
  diffMark: DiffMarkKind | undefined;
  snapshot: DesignDiagramProps["snapshot"];
  stageRef: React.RefObject<HTMLDivElement | null>;
  showSource?: boolean;
  address: DesignDiagramProps["address"];
  onNavigate: DesignDiagramProps["onNavigate"];
  onAskSelection?: (subject: string) => void;
  focusSelection?: { token: number; onReturnFocus?: () => boolean };
  onMobileSheetChange?: (open: boolean) => void;
  onClear: () => void;
}) {
  const [narrow, setNarrow] = useState(() =>
    typeof window !== "undefined" && typeof window.matchMedia === "function"
      ? window.matchMedia("(max-width: 900px)").matches
      : false,
  );
  const [mobileExpanded, setMobileExpanded] = useState(false);
  const panelRef = useRef<HTMLElement | null>(null);
  const showButtonRef = useRef<HTMLButtonElement | null>(null);
  const openedFromShelfRef = useRef(false);
  const lastFocusedTokenRef = useRef(0);

  useEffect(() => {
    setMobileExpanded(false);
    openedFromShelfRef.current = false;
    onMobileSheetChange?.(false);
  }, [itemKey]);

  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia("(max-width: 900px)");
    const update = () => setNarrow(mq.matches);
    update();
    mq.addEventListener("change", update);
    return () => mq.removeEventListener("change", update);
  }, []);

  useEffect(() => {
    onMobileSheetChange?.(narrow && mobileExpanded);
    return () => onMobileSheetChange?.(false);
  }, [narrow, mobileExpanded, onMobileSheetChange]);

  const showPanel = !narrow || mobileExpanded;
  const showShelf = narrow && !mobileExpanded;

  // Move keyboard focus onto the newly selected result after cross-scope or
  // toolbar service lookup so focus never drops to document.body on view mount.
  useEffect(() => {
    const token = focusSelection?.token ?? 0;
    if (token <= 0 || token === lastFocusedTokenRef.current) return;
    lastFocusedTokenRef.current = token;
    const frame = window.requestAnimationFrame(() => {
      if (narrow) {
        showButtonRef.current?.focus({ preventScroll: true });
        showButtonRef.current?.scrollIntoView({ block: "nearest" });
      } else {
        panelRef.current?.focus({ preventScroll: true });
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [focusSelection?.token, itemKey, narrow]);

  // On mobile viewports, scroll the selected node into the visible band above
  // the open bottom sheet so long descriptions never obscure the chosen node.
  useEffect(() => {
    if (!narrow || !mobileExpanded) return;
    const align = () => keepSelectionVisibleAboveSheet(stageRef.current, panelRef.current);
    const frame = window.requestAnimationFrame(() => {
      align();
      window.requestAnimationFrame(align);
    });
    window.addEventListener("resize", align);
    return () => {
      window.cancelAnimationFrame(frame);
      window.removeEventListener("resize", align);
    };
  }, [narrow, mobileExpanded, itemKey, stageRef]);

  const dismiss = () => {
    if (narrow && openedFromShelfRef.current) {
      openedFromShelfRef.current = false;
      setMobileExpanded(false);
      onMobileSheetChange?.(false);
      window.requestAnimationFrame(() => showButtonRef.current?.focus({ preventScroll: true }));
      return;
    }
    onClear();
    if (!focusSelection?.onReturnFocus?.()) {
      window.requestAnimationFrame(() => {
        const viewerEl = stageRef.current?.querySelector<HTMLElement>(".mdl-viewer");
        viewerEl?.focus({ preventScroll: true });
      });
    }
  };

  useEffect(() => {
    if (!showPanel) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape") return;
      event.preventDefault();
      dismiss();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  });

  const title = record?.fromName !== undefined && record.toName !== undefined
    ? `${record.fromName} → ${record.toName}`
    : service?.title ?? record?.name ?? stream?.key ?? record?.description ?? itemKey;
  const kindLabel = service !== undefined ? "Service" : stream !== undefined ? "Event stream" : record?.kind ?? "Item";
  const description = service?.description ?? stream?.description ?? (record?.name === undefined ? undefined : record.description);
  const callers = snapshot.service_contracts.flatMap((item) => item.methods.filter((method) =>
    method.callers.some((caller) => caller.relationship_key === itemKey)).map((method) => ({ item, method })));
  const relatedFlows = (snapshot.flows ?? []).filter((flow) => {
    if (service !== undefined) {
      const serviceAreas = new Set((snapshot.areas ?? [])
        .filter((area) => area.container_key === itemKey)
        .map((area) => area.key));
      return flow.steps.some((step) => step.actor_key === itemKey || (step.area_key !== undefined && serviceAreas.has(step.area_key)));
    }
    return false;
  });
  const docPath = service === undefined ? undefined : snapshot.design_docs?.service_docs[service.service_key];
  const diffMeta = diffMark === undefined ? undefined : DIFF_MARK_META.find((item) => item.mark === diffMark);

  return (
    <div
      ref={slotRef}
      className="diagram-card"
      data-diagram-card-presentation={floating ? "architecture" : "inline"}
      data-diagram-card-floating={floating ? "true" : undefined}
    >
      {showShelf ? (
        <div
          className="diagram-card-shelf"
          onKeyDown={(event) => {
            if (event.defaultPrevented || event.key !== "Escape") return;
            event.preventDefault();
            dismiss();
          }}
        >
          <span className="diagram-card-selection">Selected {title}</span>
          <Button
            ref={showButtonRef}
            variant="ghost"
            aria-expanded={mobileExpanded}
            onClick={() => {
              openedFromShelfRef.current = true;
              onMobileSheetChange?.(true);
              setMobileExpanded(true);
              window.requestAnimationFrame(() => panelRef.current?.focus({ preventScroll: true }));
            }}
          >
            Show details
          </Button>
        </div>
      ) : null}
      {showPanel ? (
        <section
          ref={panelRef}
          className="diagram-card-panel"
          aria-label="Selected diagram item"
          tabIndex={-1}
        >
          <header className="diagram-card-head">
            <div className="diagram-card-heading">
              <div className="diagram-card-tags">
                <span>{kindLabel}</span>
                {diffMeta === undefined ? null : <Badge variant={diffMeta.variant}>{diffMeta.label}</Badge>}
              </div>
              <h3>{title}</h3>
              {record?.technology === undefined ? null : <p className="diagram-card-meta">{record.technology}</p>}
            </div>
            <div className="diagram-card-close">
              <Button variant="ghost" aria-label="Close diagram details" title="Close" onClick={dismiss}>
                <Icon name="close" />
              </Button>
            </div>
          </header>
          <div className="diagram-card-content">
            {description === undefined ? null : <p>{description}</p>}
            {service !== undefined && service.methods.length > 0 ? (
              <div>
                <h4>Operations</h4>
                <ul>
                  {service.methods.slice(0, 6).map((method) => (
                    <li key={method.exposure_key}>
                      <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key, exposure: method.exposure_key })}
                        onNavigate={onNavigate}>
                        {method.name}
                      </WorkspaceLink>
                    </li>
                  ))}
                  {service.methods.length > 6 ? <li>+{service.methods.length - 6} more in Contracts</li> : null}
                </ul>
              </div>
            ) : null}
            {stream !== undefined && Object.keys(stream.topics).length > 0 ? (
              <div>
                <h4>Topics</h4>
                <ul>
                  {Object.entries(stream.topics).map(([topicKey, topic]) => (
                    <li key={topicKey}><code>{topicKey}</code>{topic.description ? ` — ${topic.description}` : ""}</li>
                  ))}
                </ul>
              </div>
            ) : null}
            {callers.length > 0 ? (
              <div>
                <h4>Calls</h4>
                <ul>
                  {callers.map(({ item, method }) => (
                    <li key={`${item.service_key}/${method.exposure_key}`}>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: item.service_key, exposure: method.exposure_key })}
                        onNavigate={onNavigate}
                      >
                        {item.title} · {method.name}
                      </WorkspaceLink>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
            {relatedFlows.length > 0 ? (
              <div>
                <h4>Flows</h4>
                <ul>
                  {relatedFlows.map((flow) => (
                    <li key={flow.key}>
                      <WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>
                        {flow.title}
                      </WorkspaceLink>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
            {service !== undefined || docPath !== undefined || onAskSelection !== undefined ? (
              <footer>
                {service === undefined ? null : (
                  <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })} onNavigate={onNavigate}>
                    Open in Contracts <Icon name="arrow" />
                  </WorkspaceLink>
                )}
                {service === undefined || !showSource ? null : (
                  <WorkspaceLink address={address({ kind: "source", declaration: { service: service.service_key } })} onNavigate={onNavigate}>
                    Source
                  </WorkspaceLink>
                )}
                {docPath === undefined ? null : (
                  <WorkspaceLink address={address({ kind: "document", file: docPath })} onNavigate={onNavigate}>
                    Read in Design doc <Icon name="arrow" />
                  </WorkspaceLink>
                )}
                {onAskSelection === undefined ? null : (
                  <LinkButton variant="text" onClick={() => onAskSelection(`${kindLabel}: ${title}`)}>
                    Ask Architect
                  </LinkButton>
                )}
              </footer>
            ) : null}
          </div>
        </section>
      ) : null}
    </div>
  );
}

// placeDiagramCard implements DDD's 4-corner collision-avoiding placement:
// picks the first non-overlapping corner ([right, left] x [top, bottom]) at a
// 12px margin, or falls back to "below" when all four overlap the selected node.
function placeDiagramCard(slot: HTMLDivElement, host: HTMLDivElement) {
  if (typeof window === "undefined" || (typeof window.matchMedia === "function" && window.matchMedia("(max-width: 900px)").matches)) {
    delete slot.dataset.placement;
    return;
  }
  const panel = slot.querySelector<HTMLElement>(".diagram-card-panel");
  const selected = host.querySelector<Element>("g.node.selected, g.edge.mdl-selected");
  if (panel === null || selected === null) return;
  const frame = host.getBoundingClientRect();
  const item = selected.getBoundingClientRect();
  const { width, height } = panel.getBoundingClientRect();
  if (frame.width === 0 || width === 0 || height === 0) return;
  const offset = 12;
  const xs = [frame.right - width - offset, frame.left + offset];
  const ys = [frame.top + offset, frame.bottom - height - offset];
  const spot = ys.flatMap((y) => xs.map((x) => ({ x, y }))).find(({ x, y }) =>
    item.right < x || item.left > x + width || item.bottom < y || item.top > y + height);
  slot.dataset.placement = spot !== undefined ? "over" : "below";
  if (spot === undefined) return;
  const parent = slot.offsetParent instanceof HTMLElement ? slot.offsetParent.getBoundingClientRect() : frame;
  slot.style.setProperty("--diagram-card-x", `${spot.x - parent.left}px`);
  slot.style.setProperty("--diagram-card-y", `${spot.y - parent.top}px`);
}

// keepSelectionVisibleAboveSheet scrolls the enclosing scroll container so the
// selected node stays visible between the sticky top bar and an open mobile sheet.
function keepSelectionVisibleAboveSheet(stage: HTMLDivElement | null, panel: HTMLElement | null) {
  if (stage === null || panel === null) return;
  const selected = stage.querySelector<Element>("g.node.selected, g.edge.mdl-selected") ?? stage;
  const sheetRect = panel.getBoundingClientRect();
  const selectedRect = selected.getBoundingClientRect();
  if (sheetRect.height === 0 || selectedRect.height === 0) return;
  const topbar = document.querySelector<HTMLElement>(".workspace-bar");
  const visibleTop = (topbar?.getBoundingClientRect().bottom ?? 0) + 12;
  const visibleBottom = sheetRect.top - 16;
  if (visibleBottom <= visibleTop) return;
  let delta = 0;
  if (selectedRect.bottom > visibleBottom) {
    delta = selectedRect.bottom - visibleBottom;
    const stageRect = stage.getBoundingClientRect();
    const extraForStageBottom = stageRect.bottom - visibleBottom;
    if (extraForStageBottom > delta) {
      const maxShiftKeepingTop = Math.max(0, selectedRect.top - visibleTop);
      delta = Math.min(extraForStageBottom, maxShiftKeepingTop);
    }
  } else if (selectedRect.top < visibleTop) {
    delta = selectedRect.top - visibleTop;
  }
  if (Math.abs(delta) < 1) return;
  const main = stage.closest<HTMLElement>("main");
  if (main !== null) {
    const overflowY = window.getComputedStyle(main).overflowY;
    if ((overflowY === "auto" || overflowY === "scroll") && main.scrollHeight > main.clientHeight) {
      main.scrollTop += delta;
      return;
    }
  }
  window.scrollTo(window.scrollX, window.scrollY + delta);
}

// diagramLegendData inspects the active Model view so the legend lists only the
// element kinds, relationship types, and diff marks actually visible on screen.
function diagramLegendData(
  json: string,
  viewKey: string,
  diffMarks: ModelViewerProps["diffMarks"],
  embedded: boolean,
  proposed?: ModelViewerProps["proposed"],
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
  if (proposed !== undefined) {
    for (const el of proposed.elements) {
      visibleKeys.add(el.key);
      for (const tag of el.tags ?? []) {
        if (roleSet.has(tag)) presentRoles.add(tag);
      }
    }
    for (const rel of proposed.relationships) {
      visibleKeys.add(rel.key);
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
  if ((proposed?.relationships.length ?? 0) > 0) {
    presentEdges.add("Relationship");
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

// selectionRecord reads the named item (or proposed preview element/edge) in
// the same Model document the viewer drew.
function selectionRecord(
  json: string,
  key: string,
  proposed?: ModelViewerProps["proposed"],
): SelectionRecord | undefined {
  if (proposed !== undefined) {
    const propEl = proposed.elements.find((item) => item.key === key);
    if (propEl !== undefined) {
      return {
        kind: propEl.kind ?? "Proposed service",
        name: propEl.name,
        description: propEl.description,
        technology: propEl.technology,
      };
    }
    const propRel = proposed.relationships.find((item) => item.key === key);
    if (propRel !== undefined) {
      return {
        kind: "Proposed relationship",
        description: propRel.description,
        technology: propRel.technology,
        fromName: propRel.sourceKey,
        toName: propRel.destinationKey,
      };
    }
  }
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return undefined;
  }
  if (!isRecord(design) || !isRecord(design.model)) return undefined;
  const namesByID = new Map<string, string>();
  const pending: { item: Record<string, unknown>; isRelationship: boolean }[] = [{ item: design.model, isRelationship: false }];
  const all: { item: Record<string, unknown>; isRelationship: boolean }[] = [];
  while (pending.length > 0) {
    const entry = pending.pop();
    if (entry === undefined) break;
    const { item } = entry;
    all.push(entry);
    if (!entry.isRelationship && typeof item.id === "string" && typeof item.name === "string") {
      namesByID.set(item.id, item.name);
    }
    for (const kind of ["people", "softwareSystems", "containers", "components", "relationships"]) {
      const records = item[kind];
      if (Array.isArray(records)) {
        for (const record of records) {
          if (isRecord(record)) pending.push({ item: record, isRelationship: kind === "relationships" });
        }
      }
    }
  }
  for (const { item, isRelationship } of all) {
    if ((item.key ?? item.id) !== key) continue;
    if (isRelationship) {
      const fromID = typeof item.sourceId === "string" ? item.sourceId : undefined;
      const toID = typeof item.destinationId === "string" ? item.destinationId : undefined;
      return {
        kind: "Relationship",
        description: typeof item.description === "string" ? item.description : undefined,
        technology: typeof item.technology === "string" ? item.technology : undefined,
        fromName: fromID === undefined ? undefined : namesByID.get(fromID) ?? fromID,
        toName: toID === undefined ? undefined : namesByID.get(toID) ?? toID,
      };
    }
    const tags = splitTags(item.tags);
    const kind = tags.includes("Person") ? "Person"
      : tags.includes("External") ? "Outside system"
        : tags.includes("Event stream") ? "Event stream"
          : tags.includes("State store") ? "Data store"
            : tags.includes("Software System") ? "System"
              : "Service";
    return {
      kind,
      name: typeof item.name === "string" ? item.name : undefined,
      description: typeof item.description === "string" ? item.description : undefined,
      technology: typeof item.technology === "string" ? item.technology : undefined,
    };
  }
  return undefined;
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
