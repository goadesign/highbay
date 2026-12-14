// The workspace uses one viewer for proposal, flow, and project diagrams,
// paired with the DDD 4-corner collision-avoiding selection card, fullscreen
// maximize/restore, readable sequence sizing, and dynamic SVG legend.
import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ModelViewer, type ModelViewerHandle, type ModelViewerProps } from "@goadesign/model-viewer";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { Outcome } from "../transport";
import type { Operations } from "../types";
import {
  DIFF_MARK_META, DiagramSelectionCard, isRecord, placeDiagramCard, selectionRecord, splitTags,
  type DiagramSnapshot, type DiffMarkKind,
} from "./diagram-card";
import {
  C4_MIN_READABLE_SCALE, SEQUENCE_FIXED_SCALE, computeCenteredZoomLayout,
  computeDiagramFit, computeResizedDiagramState, type DiagramViewportLayout,
} from "./diagram-layout";
import { Icon } from "./icon";
import { usePresence } from "./motion";
import { Button } from "./primitives";

export { computeCenteredZoomLayout, computeDiagramFit, computeResizedDiagramState };

const useClientLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

type ExportView = Operations["export_agreed_design_view"];

// AgreedDiagramExport renders the chosen view from the recorded agreement.
export type AgreedDiagramExport = (input: ExportView["request"]) => Promise<Outcome<ExportView["result"]>>;

interface DesignDiagramProps extends Pick<ModelViewerProps,
  "presentation" | "highlightedKeys" | "dimUnhighlighted" | "diffMarks" | "proposed"> {
  scope: string;
  viewKey: string;
  embedded?: boolean;
  headerControls?: React.ReactNode;
  snapshot: DiagramSnapshot;
  exportAgreed?: AgreedDiagramExport;
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onAskSelection?: (subject: string) => void;
  selection?: { key?: string; onChange: (key?: string) => void };
  focusSelection?: { token: number; onReturnFocus?: () => boolean };
  arrangement?: { saved: string; editing?: boolean; onChange?: (viewKey: string, layoutJson: string) => void };
  // True while the Independent review overlay pane covers the stage's
  // right edge. Fits centre the diagram in the uncovered remainder,
  // measured from the pane's own rectangle so the pane's CSS width is
  // the only place that number lives.
  overlayOpen?: boolean;
}

type RoleShape = "person" | "rounded" | "box" | "cylinder" | "pipe";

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

const READABLE_TEXT_FLOOR = 6;

// DesignDiagram fits the named scope on entry and keeps its chosen form as
// the person pans, zooms, maximizes, or selects a part of the design.
export function DesignDiagram(props: DesignDiagramProps) {
  return <FittedDiagram key={JSON.stringify([props.snapshot.request_revision, props.viewKey, props.presentation, props.arrangement?.editing])}
    {...props} />;
}

function FittedDiagram({
  scope, embedded = false, headerControls, snapshot, address, onNavigate, onAskSelection, selection, focusSelection, arrangement, exportAgreed, overlayOpen = false, ...props
}: DesignDiagramProps) {
  const figure = useRef<HTMLElement | null>(null);
  const host = useRef<HTMLDivElement | null>(null);
  const scroller = useRef<HTMLDivElement | null>(null);
  const viewer = useRef<ModelViewerHandle | null>(null);
  const cardSlot = useRef<HTMLDivElement | null>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  const maximizeButton = useRef<HTMLButtonElement | null>(null);
  const panned = useRef(false);
  const userZoomed = useRef(false);
  const [mode, setMode] = useState<"fit" | "compact" | "details">(
    arrangement?.editing ? "details" : embedded ? "compact" : "fit",
  );
  const [maximized, setMaximized] = useState(false);
  const maximizePresence = usePresence(maximized, backdrop);
  const [ready, setReady] = useState(false);
  const [smallNames, setSmallNames] = useState(false);
  const [mobileSheetOpen, setMobileSheetOpen] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [previewKey, setPreviewKey] = useState<string>();
  // Width of the stage the Independent review overlay pane covers,
  // measured from the pane element so its CSS owns the number.
  const [paneInsetRight, setPaneInsetRight] = useState(0);
  const viewportInsetRight = overlayOpen ? paneInsetRight : 0;
  useClientLayoutEffect(() => {
    if (!overlayOpen) {
      setPaneInsetRight(0);
      return;
    }
    const measure = () => {
      const stage = host.current;
      if (stage === null) return;
      const pane = stage.ownerDocument.querySelector<HTMLElement>('.dp[data-place="overlay"]');
      if (pane === null) return;
      const stageRect = stage.getBoundingClientRect();
      const paneRect = pane.getBoundingClientRect();
      setPaneInsetRight(Math.min(Math.max(stageRect.right - paneRect.left, 0), stageRect.width));
    };
    measure();
    window.addEventListener("resize", measure);
    return () => window.removeEventListener("resize", measure);
  }, [overlayOpen]);
  const selectedKey = selection === undefined ? previewKey : selection.key;
  const select = selection === undefined ? setPreviewKey : selection.onChange;
  const record = selectedKey === undefined ? undefined : selectionRecord(snapshot.model_json, selectedKey, props.proposed);
  const service = selectedKey === undefined ? undefined :
    snapshot.service_contracts.find((item) => item.container_key === selectedKey) ??
    snapshot.service_contracts.find((item) => item.service_key === selectedKey);
  const stream = selectedKey === undefined ? undefined : snapshot.pulse_streams?.find((item) => item.key === selectedKey);
  const pool = selectedKey === undefined ? undefined : snapshot.pulse_pools?.find((item) => item.key === selectedKey);
  const sequence = props.presentation === "sequence";
  const compact = mode === "compact";
  const effectiveEmbedded = embedded && !maximized;
  const fullDiagram = !effectiveEmbedded && !sequence;
  const useArrangement = !sequence && !compact && arrangement !== undefined;
  const captureArrangement = useArrangement ? arrangement.onChange : undefined;
  const legend = useMemo(
    () => sequence ? undefined : diagramLegendData(snapshot.model_json, props.viewKey, props.diffMarks, props.proposed),
    [sequence, snapshot.model_json, props.viewKey, props.diffMarks, props.proposed],
  );
  const hasSelection = selectedKey !== undefined && (record !== undefined || service !== undefined || stream !== undefined || pool !== undefined);
  const selectedDiffMark = selectedKey === undefined ? undefined : props.diffMarks?.[selectedKey];
  const selectionPresence = usePresence(hasSelection, cardSlot);
  const cardDetails = hasSelection ? { itemKey: selectedKey, record, service, stream, pool, diffMark: selectedDiffMark } : undefined;
  const lastCardDetails = useRef(cardDetails);
  useClientLayoutEffect(() => {
    if (cardDetails !== undefined) lastCardDetails.current = cardDetails;
  }, [cardDetails]);

  // Treat maximized mode as a true modal surface: move focus onto Restore when
  // opened, trap Tab/Shift+Tab inside the maximized figure, and restore on Escape
  // when no selection card consumes Escape first.
  useEffect(() => {
    if (!maximized) return;
    const focusFrame = window.requestAnimationFrame(() => {
      if (figure.current !== null && !figure.current.contains(document.activeElement)) {
        maximizeButton.current?.focus({ preventScroll: true });
      }
    });
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Tab") {
        const root = figure.current;
        if (root === null) return;
        const focusables = Array.from(root.querySelectorAll<HTMLElement>(
          'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])',
        )).filter((el) => el.offsetParent !== null || el.getClientRects().length > 0);
        if (focusables.length === 0) return;
        const first = focusables[0];
        const last = focusables[focusables.length - 1];
        const active = document.activeElement;
        if (event.shiftKey) {
          if (active === first || !root.contains(active)) {
            event.preventDefault();
            last.focus({ preventScroll: true });
          }
        } else if (active === last || !root.contains(active)) {
          event.preventDefault();
          first.focus({ preventScroll: true });
        }
        return;
      }
      if (event.defaultPrevented || event.key !== "Escape" || hasSelection) return;
      event.preventDefault();
      setMaximized(false);
      if (embedded && !sequence) {
        setReady(false);
        setMode("compact");
      }
      window.requestAnimationFrame(() => maximizeButton.current?.focus({ preventScroll: true }));
    };
    document.addEventListener("keydown", onKeyDown);
    return () => {
      window.cancelAnimationFrame(focusFrame);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [maximized, hasSelection, embedded, sequence]);

  // Refit the diagram synchronously after entering or leaving maximized viewport mode
  // so layout and hit targets match before the next frame paints.
  useClientLayoutEffect(() => {
    if (!ready) return;
    const stage = host.current;
    const diagram = viewer.current;
    if (stage === null || diagram === null) return;
    panned.current = false;
    userZoomed.current = false;
    fitDiagramCentered(stage, scroller.current, diagram, { sequence, readable: mode === "details", insetRight: viewportInsetRight });
    if (!effectiveEmbedded && cardSlot.current !== null) {
      placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
    }
  }, [maximized, ready, sequence, mode, effectiveEmbedded]);

  // A detail pane docked over the canvas (the review over Architecture)
  // shrinks the visible width: re-centre the fit in what remains, unless the
  // person has panned or zoomed — their view wins.
  useClientLayoutEffect(() => {
    if (!ready || panned.current || userZoomed.current) return;
    const stage = host.current;
    const diagram = viewer.current;
    if (stage === null || diagram === null) return;
    fitDiagramCentered(stage, scroller.current, diagram, { sequence, readable: mode === "details", insetRight: viewportInsetRight });
    if (!effectiveEmbedded && cardSlot.current !== null) {
      placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
    }
  }, [viewportInsetRight, ready, sequence, mode, effectiveEmbedded]);

  // Keep zooming in, zooming out, and Show the whole diagram centered on the
  // diagram's real bounding box instead of drifting off-center.
  useEffect(() => {
    const stage = host.current;
    if (stage === null) return;
    let dragOrigin: { x: number; y: number } | null = null;
    const onPointerDown = (event: PointerEvent) => {
      if (event.target instanceof Element && event.target.closest(".mdl-zoom, .ui-diagram-expand, .mdl-menu") !== null) return;
      dragOrigin = { x: event.clientX, y: event.clientY };
    };
    const onPointerMove = (event: PointerEvent) => {
      if (dragOrigin !== null && Math.hypot(event.clientX - dragOrigin.x, event.clientY - dragOrigin.y) > 4) {
        panned.current = true;
      }
    };
    const clearDrag = () => { dragOrigin = null; };
    const applyZoom = (factor: number, cursor?: { x: number; y: number }) => {
      if (zoomDiagramCentered(stage, scroller.current, factor, panned.current, sequence, cursor, viewportInsetRight)) {
        userZoomed.current = true;
        if (compact || sequence) setSmallNames(diagramNamesBelow(stage, READABLE_TEXT_FLOOR));
        if (!effectiveEmbedded && cardSlot.current !== null) placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
      }
    };
    const applyWhole = () => {
      const diagram = viewer.current;
      if (diagram === null) return;
      panned.current = false;
      userZoomed.current = false;
      fitDiagramCentered(stage, scroller.current, diagram, { sequence, readable: false, fitWhole: true, insetRight: viewportInsetRight });
      if (compact || sequence) setSmallNames(diagramNamesBelow(stage, READABLE_TEXT_FLOOR));
      if (!effectiveEmbedded && cardSlot.current !== null) placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
    };
    const onClickCapture = (event: MouseEvent) => {
      if (!(event.target instanceof Element)) return;
      const button = event.target.closest(".mdl-zoom-in, .mdl-zoom-out, .mdl-zoom-whole");
      if (button === null) return;
      event.preventDefault();
      event.stopPropagation();
      if (button.classList.contains("mdl-zoom-in")) applyZoom(ZOOM_STEP_FACTOR);
      else if (button.classList.contains("mdl-zoom-out")) applyZoom(1 / ZOOM_STEP_FACTOR);
      else applyWhole();
    };
    const onKeyDownCapture = (event: KeyboardEvent) => {
      if (event.ctrlKey || event.metaKey || event.altKey) return;
      if (event.target instanceof Element && event.target.closest("input, textarea, select, [contenteditable], .mdl-menu") !== null) return;
      if (event.key === "+" || event.key === "=") {
        event.preventDefault();
        event.stopPropagation();
        applyZoom(ZOOM_STEP_FACTOR);
      } else if (event.key === "-") {
        event.preventDefault();
        event.stopPropagation();
        applyZoom(1 / ZOOM_STEP_FACTOR);
      } else if (event.key === "0") {
        event.preventDefault();
        event.stopPropagation();
        applyWhole();
      }
    };
    const onWheelCapture = (event: WheelEvent) => {
      if (!(event.target instanceof Element) || event.target.closest("svg") === null) return;
      if (event.deltaY === 0) return;
      event.preventDefault();
      event.stopPropagation();
      const factor = event.deltaY < 0 ? ZOOM_STEP_FACTOR : 1 / ZOOM_STEP_FACTOR;
      const rect = stage.getBoundingClientRect();
      applyZoom(factor, event.deltaY < 0
        ? { x: event.clientX - rect.left, y: event.clientY - rect.top }
        : undefined);
    };
    stage.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("pointermove", onPointerMove, true);
    window.addEventListener("pointerup", clearDrag, true);
    window.addEventListener("pointercancel", clearDrag, true);
    stage.addEventListener("click", onClickCapture, true);
    stage.addEventListener("keydown", onKeyDownCapture, true);
    stage.addEventListener("wheel", onWheelCapture, { capture: true, passive: false });
    return () => {
      stage.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("pointermove", onPointerMove, true);
      window.removeEventListener("pointerup", clearDrag, true);
      window.removeEventListener("pointercancel", clearDrag, true);
      stage.removeEventListener("click", onClickCapture, true);
      stage.removeEventListener("keydown", onKeyDownCapture, true);
      stage.removeEventListener("wheel", onWheelCapture, true);
    };
  }, [sequence, compact, effectiveEmbedded, viewportInsetRight]);

  useEffect(() => {
    const stage = host.current;
    if (stage === null) return;
    panned.current = false;
    userZoomed.current = false;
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
              if (sequence) {
                stage.style.setProperty("--sequence-content-height", `${Math.ceil(box.height * SEQUENCE_FIXED_SCALE)}px`);
              }
            }
          } catch {
            // Detached or headless SVG environments skip getBBox sizing.
          }
        }
        if (sequence) {
          // Wait one animation frame after --sequence-content-height updates layout
          // before computing the readable initial sequence scale.
          window.requestAnimationFrame(() => {
            if (viewer.current !== null && host.current !== null) {
              fitDiagramCentered(host.current, scroller.current, viewer.current, { sequence: true, readable: false, insetRight: viewportInsetRight });
              setSmallNames(diagramNamesBelow(host.current, READABLE_TEXT_FLOOR));
            }
          });
        } else {
          if (mode === "fit") {
            const canvas = readDiagramCanvas(stage);
            if (canvas !== undefined) {
              const pad = Math.min(36, canvas.width / 4, canvas.height / 4);
              const whole = Math.min(
                (canvas.width - 2 * pad) / canvas.box.width,
                (canvas.height - 2 * pad) / canvas.box.height,
              );
              if (whole < C4_MIN_READABLE_SCALE) {
                setMode("compact");
                return;
              }
            }
          }
          fitDiagramCentered(stage, scroller.current, diagram, { sequence: false, readable: mode === "details", insetRight: viewportInsetRight });
        }
        if (mode === "fit" && !sequence && diagramNamesBelow(stage, 11.5)) {
          setMode("compact");
          return;
        }
        setReady(true);
      }
      if (compact || sequence) setSmallNames(diagramNamesBelow(stage, READABLE_TEXT_FLOOR));
      if (!effectiveEmbedded && cardSlot.current !== null) {
        placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
      }
    };
    const observer = new MutationObserver(measure);
    observer.observe(stage, { subtree: true, childList: true, attributes: true, attributeFilter: ["transform", "class"] });
    measure();
    return () => observer.disconnect();
  }, [mode, sequence, snapshot.model_json, effectiveEmbedded, compact]);

  // Refit or re-center the diagram bidirectionally whenever its container
  // resizes (desktop <-> phone transitions or split-pane drags), preserving any
  // explicit user zoom level while keeping the drawing visible inside the stage.
  useEffect(() => {
    if (!ready) return;
    const stage = host.current;
    if (stage === null) return;
    let lastWidth = stage.clientWidth;
    let lastHeight = stage.clientHeight;
    let frame = 0;
    const handleResize = () => {
      const width = stage.clientWidth;
      const height = stage.clientHeight;
      if (width <= 0 || height <= 0) return;
      if (Math.abs(width - lastWidth) < 2 && Math.abs(height - lastHeight) < 2) return;
      const prevWidth = lastWidth;
      const prevHeight = lastHeight;
      lastWidth = width;
      lastHeight = height;
      refitDiagramOnResize(stage, scroller.current, {
        prevWidth,
        prevHeight,
        sequence,
        readable: mode === "details",
        userZoomed: userZoomed.current,
        hasPanned: panned.current,
        insetRight: viewportInsetRight,
      });
      if (compact || sequence) setSmallNames(diagramNamesBelow(stage, READABLE_TEXT_FLOOR));
      if (!effectiveEmbedded && cardSlot.current !== null) {
        placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
      }
    };
    const scheduleResize = () => {
      if (frame !== 0) window.cancelAnimationFrame(frame);
      frame = window.requestAnimationFrame(() => {
        frame = 0;
        handleResize();
      });
    };
    let resizeObserver: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      resizeObserver = new ResizeObserver(scheduleResize);
      resizeObserver.observe(stage);
    }
    window.addEventListener("resize", scheduleResize);
    return () => {
      if (frame !== 0) window.cancelAnimationFrame(frame);
      resizeObserver?.disconnect();
      window.removeEventListener("resize", scheduleResize);
    };
  }, [ready, maximized, sequence, mode, compact, effectiveEmbedded, viewportInsetRight]);

  // Re-place the floating desktop card whenever selection changes or the viewport resizes.
  useEffect(() => {
    if (effectiveEmbedded || !hasSelection) return;
    const stage = host.current;
    const slot = cardSlot.current;
    if (stage === null || slot === null) return;
    const reposition = () => placeDiagramCard(slot, stage, viewportInsetRight);
    reposition();
    const frame = window.requestAnimationFrame(reposition);
    let resizeObserver: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      resizeObserver = new ResizeObserver(reposition);
      resizeObserver.observe(stage);
      resizeObserver.observe(slot);
    }
    const shell = stage.closest("#highbay-workspace-view");
    let activityPanel: Element | null = null;
    const observeActivity = () => {
      const next = shell?.querySelector(".workspace-activity-panel") ?? null;
      if (activityPanel === next) return;
      if (activityPanel !== null) resizeObserver?.unobserve(activityPanel);
      activityPanel = next;
      if (activityPanel !== null) resizeObserver?.observe(activityPanel);
      reposition();
    };
    observeActivity();
    const shellObserver = typeof MutationObserver === "undefined" ? undefined : new MutationObserver(observeActivity);
    if (shell !== null) shellObserver?.observe(shell, { childList: true });
    window.addEventListener("resize", reposition);
    window.addEventListener("scroll", reposition, { capture: true, passive: true });
    return () => {
      window.cancelAnimationFrame(frame);
      shellObserver?.disconnect();
      resizeObserver?.disconnect();
      window.removeEventListener("resize", reposition);
      window.removeEventListener("scroll", reposition, true);
    };
  }, [effectiveEmbedded, hasSelection, selectedKey, maximized, viewportInsetRight]);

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

  const toggleMaximize = () => {
    const next = !maximized;
    setMaximized(next);
    if (embedded && !sequence) {
      setReady(false);
      setMode(next ? "fit" : "compact");
    }
    if (!next) {
      window.requestAnimationFrame(() => maximizeButton.current?.focus({ preventScroll: true }));
    }
  };

  const displayedCard = cardDetails ?? lastCardDetails.current;
  const selectionCard = selectionPresence.mounted && displayedCard !== undefined ? (
    <DiagramSelectionCard
      {...displayedCard}
      open={hasSelection}
      slotRef={cardSlot}
      floating={!effectiveEmbedded}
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
  ) : null;

  return (
    <>
      {maximizePresence.mounted ? (
        <div ref={backdrop} className="ui-diagram-backdrop" data-state={maximizePresence.state}
          aria-hidden="true" inert={!maximized} onClick={toggleMaximize} />
      ) : null}
      <figure
        ref={figure}
        className="ui-design-diagram"
        role={maximized ? "dialog" : undefined}
        aria-modal={maximized ? "true" : undefined}
        aria-label={scope}
        data-maximized={maximized ? "true" : undefined}
        data-mobile-sheet-open={mobileSheetOpen ? "true" : undefined}
      >
        {effectiveEmbedded ? null : (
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
              <Button
                ref={maximizeButton}
                variant="ghost"
                aria-label={maximized ? "Restore diagram size" : "Maximize diagram"}
                aria-pressed={maximized}
                title={maximized ? "Restore size (Esc)" : "Maximize diagram"}
                onClick={toggleMaximize}
              >
                <Icon name={maximized ? "restore" : "maximize"} />
                <span>{maximized ? "Restore" : "Maximize"}</span>
              </Button>
            </div>
          </div>
        )}
        <div className="ui-diagram-canvas">
          <div
            className="ui-design-diagram-stage"
            ref={host}
            data-model-compact={compact ? "true" : undefined}
            data-embedded={effectiveEmbedded ? "true" : undefined}
            data-diagram-full={fullDiagram ? "true" : undefined}
            data-diagram-presentation={props.presentation}
          >
            <div className="ui-diagram-scroll" ref={scroller}>
              <ModelViewer {...props} modelJson={snapshot.model_json} key={mode} ref={viewer} icons={false} nameOnly={compact}
                selectedKey={selectedKey ?? null} onSelect={(key) => select(key ?? undefined)}
                minimumTextSize={compact || sequence ? READABLE_TEXT_FLOOR : undefined} minimumMarkedStrokeWidth={1.5}
                layoutJson={useArrangement ? arrangement.saved : undefined}
                onSaveLayout={captureArrangement === undefined ? undefined : (view, layout) => {
                  captureArrangement(view, JSON.stringify(layout));
                }} />
            </div>
            {effectiveEmbedded ? (
              <div className="ui-diagram-expand">
                <Button
                  ref={maximizeButton}
                  variant="ghost"
                  aria-label="Maximize diagram"
                  title="Maximize diagram"
                  onClick={toggleMaximize}
                >
                  <Icon name="maximize" />
                </Button>
              </div>
            ) : null}
          </div>
          {effectiveEmbedded ? null : selectionCard}
        </div>
        {legend !== undefined ? <DiagramLegend legend={legend} embedded={effectiveEmbedded} /> : null}
        {(compact || sequence) && smallNames && !hasSelection ? <p className="model-scale-hint">Zoom or select to read names</p> : null}
        {exportError === null ? null : <p role="alert">{exportError}</p>}
        {effectiveEmbedded ? selectionCard : null}
      </figure>
    </>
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

const ZOOM_STEP_FACTOR = 1.2;

// readDiagramCanvas returns the active SVG, g.zoom element, real content bounds,
// and visible stage viewport dimensions for centered fitting and zooming.
function readDiagramCanvas(stage: HTMLElement) {
  const svg = stage.querySelector("svg");
  const drawing = svg?.querySelector("g.zoom");
  if (!(svg instanceof SVGSVGElement) || !(drawing instanceof SVGGraphicsElement)) return undefined;
  let box: DOMRect;
  try {
    box = drawing.getBBox();
  } catch {
    return undefined;
  }
  const width = stage.clientWidth;
  const height = stage.clientHeight;
  if (box.width <= 0 || box.height <= 0 || width <= 0 || height <= 0) return undefined;
  return { svg, drawing, box, width, height };
}

function applyDiagramLayout(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  svg: SVGSVGElement,
  drawing: SVGGraphicsElement,
  layout: DiagramViewportLayout,
) {
  drawing.setAttribute("transform", `translate(${layout.tx}, ${layout.ty}) scale(${layout.scale})`);
  svg.setAttribute("width", String(layout.canvasWidth));
  svg.setAttribute("height", String(layout.canvasHeight));
  if (layout.scrollX) {
    stage.dataset.scrollX = "true";
    stage.style.setProperty("--diagram-scroll-width", `${layout.canvasWidth}px`);
  } else {
    delete stage.dataset.scrollX;
    stage.style.removeProperty("--diagram-scroll-width");
  }
  if (layout.scrollY) {
    stage.dataset.scrollY = "true";
    stage.style.setProperty("--diagram-scroll-height", `${layout.canvasHeight}px`);
  } else {
    delete stage.dataset.scrollY;
    stage.style.removeProperty("--diagram-scroll-height");
  }
  if (scroller !== null) {
    scroller.scrollLeft = layout.scrollLeft;
    scroller.scrollTop = layout.scrollTop;
  }
}

function readCurrentTransform(drawing: SVGGraphicsElement) {
  const raw = drawing.getAttribute("transform") ?? "";
  const scaleMatch = raw.match(/scale\(([^)]+)\)/);
  const transMatch = raw.match(/translate\(([^,]+),\s*([^)]+)\)/);
  return {
    curScale: scaleMatch !== null ? Number.parseFloat(scaleMatch[1]) || 1 : 1,
    curTx: transMatch !== null ? Number.parseFloat(transMatch[1]) || 0 : 0,
    curTy: transMatch !== null ? Number.parseFloat(transMatch[2]) || 0 : 0,
  };
}

// fitDiagramCentered centers both C4 and sequence diagrams on their real SVG
// bounding box with readable typography bounds and horizontal scroll when wide.
function fitDiagramCentered(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  diagram: ModelViewerHandle,
  options: { sequence: boolean; readable: boolean; fitWhole?: boolean; insetRight?: number },
) {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) {
    diagram.fit();
    return;
  }
  const layout = computeDiagramFit({
    box: canvas.box,
    width: canvas.width,
    height: canvas.height,
    sequence: options.sequence,
    readable: options.readable,
    fitWhole: options.fitWhole,
    insetRight: options.insetRight,
  });
  applyDiagramLayout(stage, scroller, canvas.svg, canvas.drawing, layout);
}

function refitDiagramOnResize(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  options: {
    prevWidth: number;
    prevHeight: number;
    sequence: boolean;
    readable: boolean;
    userZoomed: boolean;
    hasPanned: boolean;
    insetRight?: number;
  },
) {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) return;
  const { curScale, curTx, curTy } = readCurrentTransform(canvas.drawing);
  const layout = computeResizedDiagramState({
    box: canvas.box,
    width: canvas.width,
    height: canvas.height,
    prevWidth: options.prevWidth,
    prevHeight: options.prevHeight,
    curScale,
    curTx,
    curTy,
    curScrollLeft: scroller?.scrollLeft ?? 0,
    curScrollTop: scroller?.scrollTop ?? 0,
    sequence: options.sequence,
    readable: options.readable,
    userZoomed: options.userZoomed,
    hasPanned: options.hasPanned,
    insetRight: options.insetRight,
  });
  applyDiagramLayout(stage, scroller, canvas.svg, canvas.drawing, layout);
}

// zoomDiagramCentered keeps the diagram's real bounding box centered in the
// viewport while zooming in or out, preserves the readable top edge of an
// oversized sequence before manual panning, and re-centers smoothly whenever
// zooming out fits the diagram back inside the viewport after manual panning.
function zoomDiagramCentered(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  factor: number,
  hasPanned: boolean,
  sequence: boolean,
  cursor?: { x: number; y: number },
  insetRight = 0,
): boolean {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) return false;
  const { svg, drawing, box, width, height } = canvas;
  const { curScale, curTx, curTy } = readCurrentTransform(drawing);
  const layout = computeCenteredZoomLayout({
    box,
    width,
    height,
    curScale,
    curTx,
    curTy,
    curScrollLeft: scroller?.scrollLeft ?? 0,
    curScrollTop: scroller?.scrollTop ?? 0,
    factor,
    hasPanned,
    sequence,
    cursor,
    insetRight,
  });
  if (layout === undefined) return false;
  applyDiagramLayout(stage, scroller, svg, drawing, layout);
  return true;
}

// diagramLegendData inspects the active Model view so the legend lists only the
// element kinds, relationship types, and diff marks actually visible on screen.
function diagramLegendData(
  json: string,
  viewKey: string,
  diffMarks: ModelViewerProps["diffMarks"],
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
    edges: LEGEND_EDGES.filter((edge) => presentEdges.has(edge.tag)),
    marks: DIFF_MARK_META.map(({ mark }) => mark).filter((mark) => presentMarks.has(mark)),
  };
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
