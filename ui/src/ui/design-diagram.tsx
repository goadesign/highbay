// The workspace uses one viewer for proposal, flow, and project diagrams,
// paired with the DDD 4-corner collision-avoiding selection card, fullscreen
// maximize/restore, readable sequence sizing, and dynamic SVG legend.
import React, { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ModelViewer, type ModelViewerHandle, type ModelViewerProps } from "@goadesign/model-viewer";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import { AgreedDiagramExportContext } from "./agreed-diagram-export";
import {
  DIFF_MARK_META, DiagramSelectionCard, isRecord, placeDiagramCard, selectionRecord, splitTags,
  type DiagramSnapshot, type DiffMarkKind,
} from "./diagram-card";
import {
  C4_READING_SCALE, READABLE_LABEL_SIZE, SEQUENCE_READING_SCALE, computeCenteredZoomLayout,
  changeReadingHeight, computeDiagramFit, computeResizedDiagramState, diagramFrameSize, diagramInteractionMarks, fitDiagramCentered,
  newDiagramInteractionMark, readDiagramViewport, readingZoomAnchor, refitDiagramOnResize,
  revealDiagramMark, sameDiagramViewport, smallestDiagramLabel, zoomDiagramCentered,
  type DiagramViewportPosition, type DiagramZoomAnchor,
} from "./diagram-layout";
import { Icon } from "./icon";
import { usePresence } from "./motion";
import { Button, LinkButton } from "./primitives";

export { computeCenteredZoomLayout, computeDiagramFit, computeResizedDiagramState };

// CONTROL_STRIP_HEIGHT is the row of controls below an embedded drawing, with
// its line and the stage's borders.
const CONTROL_STRIP_HEIGHT = 39;

const useClientLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

interface DesignDiagramProps extends Pick<ModelViewerProps,
  "presentation" | "highlightedKeys" | "diffMarks" | "proposed"> {
  scope: string;
  viewKey: string;
  embedded?: boolean;
  embeddedAction?: React.ReactNode;
  header?: { caption: string | null; actionVariant: "ghost" | "secondary" };
  headerControls?: React.ReactNode;
  snapshot: DiagramSnapshot;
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

// DiagramViewFacts is what one read of the active Model view tells the page.
interface DiagramViewFacts {
  readonly legend: LegendData;
  // True when the saved view holds a box, so a file without proposed changes shows something.
  readonly hasSavedDrawing: boolean;
}

const UNREADABLE_VIEW: DiagramViewFacts = { legend: { roles: [], edges: [], marks: [] }, hasSavedDrawing: false };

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

// DesignDiagram fits the named scope on entry and keeps its chosen form as
// the person pans, zooms, maximizes, or selects a part of the design.
export function DesignDiagram(props: DesignDiagramProps) {
  return <FittedDiagram key={JSON.stringify([
    props.snapshot.request_revision, props.snapshot.head_commit, props.viewKey,
    props.presentation, props.arrangement?.editing,
  ])}
    {...props} />;
}

function FittedDiagram({
  scope, embedded = false, embeddedAction, header, headerControls, snapshot, address, onNavigate,
  onAskSelection, selection, focusSelection, arrangement, overlayOpen = false, ...props
}: DesignDiagramProps) {
  const exportAgreed = useContext(AgreedDiagramExportContext);
  // An option preview draws a choice, not the agreement, even on an agreed design.
  const drawsAgreement = snapshot.subject_kind === "confirmed" && props.proposed === undefined;
  if (drawsAgreement && exportAgreed === undefined) {
    throw new Error("An agreed design's diagram requires AgreedDiagramExportContext");
  }
  const figure = useRef<HTMLElement | null>(null);
  const host = useRef<HTMLDivElement | null>(null);
  const scroller = useRef<HTMLDivElement | null>(null);
  const viewer = useRef<ModelViewerHandle | null>(null);
  const cardSlot = useRef<HTMLDivElement | null>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  const maximizeButton = useRef<HTMLButtonElement | null>(null);
  const panned = useRef(false);
  const userZoomed = useRef(false);
  // Fit is an explicit choice. Maximize changes only the viewport.
  const fitWhole = useRef(false);
  const viewTransition = useRef<{
    inline?: DiagramViewportPosition;
    expanded?: DiagramViewportPosition;
    pending?: DiagramViewportPosition;
  }>({});
  const resizeViewport = useRef<(() => void) | undefined>(undefined);
  const [fullDetails, setFullDetails] = useState(true);
  const [maximized, setMaximized] = useState(false);
  const maximizePresence = usePresence(maximized, backdrop);
  const [ready, setReady] = useState(false);
  const [smallLabels, setSmallLabels] = useState(false);
  const [mobileSheetOpen, setMobileSheetOpen] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [previewKey, setPreviewKey] = useState<string>();
  // Width of the stage the Independent review overlay pane covers,
  // measured from the pane element so its CSS owns the number.
  const [paneInsetRight, setPaneInsetRight] = useState(0);
  const viewportInsetRight = overlayOpen ? paneInsetRight : 0;
  const observedInsetRight = useRef(viewportInsetRight);
  useClientLayoutEffect(() => {
    if (!overlayOpen) {
      setPaneInsetRight(0);
      return;
    }
    const stage = host.current;
    const pane = stage?.ownerDocument.querySelector<HTMLElement>('.dp[data-place="overlay"]') ?? null;
    if (stage === null || pane === null) return;
    const measure = () => {
      // A hidden review leaves the diagram available. A full-width review
      // replaces it until the person returns, so there is no part to inset.
      if (pane.getClientRects().length === 0 || getComputedStyle(pane).visibility !== "visible") {
        setPaneInsetRight(0);
        return;
      }
      const stageRect = stage.getBoundingClientRect();
      const visibleWidth = pane.getBoundingClientRect().left - stageRect.left;
      setPaneInsetRight(visibleWidth > 0 && visibleWidth < stageRect.width ? stageRect.width - visibleWidth : 0);
    };
    measure();
    window.addEventListener("resize", measure);
    // Agents taking or returning the place hides or shows the pane and
    // resizes the stage without resizing the window.
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(stage);
    observer?.observe(pane);
    return () => {
      window.removeEventListener("resize", measure);
      observer?.disconnect();
    };
  }, [overlayOpen]);
  const selectedKey = selection === undefined ? previewKey : selection.key;
  const select = selection === undefined ? setPreviewKey : selection.onChange;
  const record = selectedKey === undefined ? undefined : selectionRecord(snapshot.model_json, selectedKey, props.proposed);
  const savedKey = record?.origin === "proposed" ? undefined : selectedKey;
  const service = savedKey === undefined ? undefined :
    snapshot.service_contracts.find((item) => item.container_key === savedKey) ??
    snapshot.service_contracts.find((item) => item.service_key === savedKey);
  const stream = savedKey === undefined ? undefined : snapshot.pulse_streams?.find((item) => item.key === savedKey);
  const pool = savedKey === undefined ? undefined : snapshot.pulse_pools?.find((item) => item.key === savedKey);
  const sequence = props.presentation === "sequence";
  const effectiveEmbedded = embedded && !maximized;
  // The maximized view carries its own caption with the picker behind it.
  const caption = header === undefined || maximized ? scope : header.caption;
  const actionVariant = maximized ? "ghost" : header?.actionVariant ?? "ghost";
  const compact = !sequence && !arrangement?.editing && !fullDetails;
  const fullDiagram = !effectiveEmbedded && !sequence;
  const useArrangement = !sequence && !compact && arrangement !== undefined;
  const captureArrangement = useArrangement ? arrangement.onChange : undefined;
  // A sequence has no key and no proposed changes, so nothing needs its view.
  const view = useMemo(
    () => sequence ? undefined : readDiagramView(snapshot.model_json, props.viewKey, props.diffMarks, props.proposed),
    [sequence, snapshot.model_json, props.viewKey, props.diffMarks, props.proposed],
  );
  // Keep diff marks (green/amber/red) intact when a flow or context highlight
  // touches both changed and unchanged elements, since ModelViewer's
  // .mdl-highlighted CSS rule overrides .mdl-diff-* stroke color.
  const effectiveHighlightedKeys = useMemo(() => {
    if (props.highlightedKeys === undefined || props.diffMarks === undefined) return props.highlightedKeys;
    const filtered = new Set<string>();
    for (const key of props.highlightedKeys) {
      if (props.diffMarks[key] === undefined) filtered.add(key);
    }
    return filtered.size > 0 ? filtered : undefined;
  }, [props.highlightedKeys, props.diffMarks]);
  const hasSelection = selectedKey !== undefined && (record !== undefined || service !== undefined || stream !== undefined || pool !== undefined);
  const selectedDiffMark = selectedKey === undefined ? undefined : props.diffMarks?.[selectedKey];
  const selectionPresence = usePresence(hasSelection, cardSlot);
  const observedKey = useRef(selectedKey);
  const measureDiagram = useRef<(() => void) | undefined>(undefined);
  const cardDetails = hasSelection ? { itemKey: selectedKey, record, service, stream, pool, diffMark: selectedDiffMark } : undefined;
  const lastCardDetails = useRef(cardDetails);
  useClientLayoutEffect(() => {
    if (cardDetails !== undefined) lastCardDetails.current = cardDetails;
  }, [cardDetails]);

  const changeMaximized = useCallback((next: boolean) => {
    const stage = host.current;
    if (stage !== null) {
      const position = readDiagramViewport(stage, scroller.current);
      const { inline, expanded } = viewTransition.current;
      // A larger frame can clamp scroll even when the reader never moves.
      // Restore the exact inline view if nothing moved in the opened frame.
      viewTransition.current = next ? { inline: position, pending: position } : {
        pending: position !== undefined && expanded !== undefined && sameDiagramViewport(position, expanded)
          ? inline : position,
      };
    }
    setMaximized(next);
    if (!next) window.requestAnimationFrame(() => maximizeButton.current?.focus({ preventScroll: true }));
  }, []);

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
      changeMaximized(false);
    };
    document.addEventListener("keydown", onKeyDown);
    return () => {
      window.cancelAnimationFrame(focusFrame);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [maximized, hasSelection, changeMaximized]);

  // The opened view resizes in place before the next frame is painted.
  useClientLayoutEffect(() => {
    if (ready) resizeViewport.current?.();
  }, [maximized, ready]);

  // A detail pane docked over the canvas (the review over Architecture)
  // shrinks the visible width: re-centre the fit in what remains, unless the
  // person has panned or zoomed — their view wins.
  useClientLayoutEffect(() => {
    observedInsetRight.current = viewportInsetRight;
    if (!ready || panned.current || userZoomed.current) return;
    const stage = host.current;
    const diagram = viewer.current;
    if (stage === null || diagram === null) return;
    fitDiagramCentered(stage, scroller.current, diagram, {
      sequence, fitWhole: fitWhole.current, insetRight: viewportInsetRight,
      embedded,
    });
    if (stage.dataset.embedded === undefined && cardSlot.current !== null) {
      placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
    }
  }, [viewportInsetRight, ready, sequence, compact]);

  const applyZoom = useCallback((factor: number, anchor?: DiagramZoomAnchor) => {
    const stage = host.current;
    if (stage === null || !zoomDiagramCentered(
      stage, scroller.current, factor, panned.current, sequence, anchor, viewportInsetRight,
    )) return false;
    userZoomed.current = true;
    fitWhole.current = false;
    setSmallLabels(smallestDiagramLabel(stage) < READABLE_LABEL_SIZE);
    if (!effectiveEmbedded && cardSlot.current !== null) placeDiagramCard(cardSlot.current, stage, viewportInsetRight);
    return true;
  }, [sequence, effectiveEmbedded, viewportInsetRight]);

  // Enlarge the labels in one step, keeping a visible selected item anchored
  // when possible. Focus the existing return-to-fit control as the link hides.
  const zoomToReadLabels = () => {
    const stage = host.current;
    if (stage === null) return;
    const smallest = smallestDiagramLabel(stage);
    if (smallest >= READABLE_LABEL_SIZE) return;
    const startsSequence = sequence && !userZoomed.current && !panned.current;
    const anchor = readingZoomAnchor(stage, viewportInsetRight, startsSequence);
    // A tenth of a pixel leaves room for rounding in the browser's SVG scale.
    if (applyZoom((READABLE_LABEL_SIZE + 0.1) / smallest, anchor)) {
      stage.querySelector<HTMLButtonElement>(".mdl-zoom-whole")?.focus({ preventScroll: true });
    }
  };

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
    const applyWhole = () => {
      const diagram = viewer.current;
      if (diagram === null) return;
      panned.current = false;
      userZoomed.current = false;
      fitWhole.current = true;
      fitDiagramCentered(stage, scroller.current, diagram, {
        sequence, fitWhole: true, insetRight: viewportInsetRight, embedded,
      });
      setSmallLabels(smallestDiagramLabel(stage) < READABLE_LABEL_SIZE);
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
      const viewport = scroller.current ?? stage;
      const rect = viewport.getBoundingClientRect();
      applyZoom(factor, event.deltaY < 0
        ? { x: event.clientX - rect.left - viewport.clientLeft, y: event.clientY - rect.top - viewport.clientTop, source: "wheel" }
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
  }, [applyZoom, sequence, effectiveEmbedded, viewportInsetRight]);

  useEffect(() => {
    const stage = host.current;
    if (stage === null) return;
    panned.current = false;
    userZoomed.current = false;
    let opening = true;
    let sized = typeof ResizeObserver === "undefined";
    let priorMarks = diagramInteractionMarks(stage);
    let shownKey = observedKey.current;
    let shownDrawing = stage.querySelector("svg");
    const measure = () => {
      const diagram = viewer.current;
      if (diagram === null || stage.querySelector(".mdl-zoom") === null) return;
      const readingSpatially = !sequence && !fitWhole.current;
      const marks = diagramInteractionMarks(stage);
      const picture = stage.querySelector("svg");
      // While the person arranges, the editor highlights what they last moved,
      // and the viewer later highlights the selection again. Neither is a new
      // selection, so the view stays where it is.
      if (observedKey.current === shownKey && picture === shownDrawing) marks.selected = priorMarks.selected;
      const addedMark = readingSpatially ? newDiagramInteractionMark(marks, priorMarks) : undefined;
      const insetRight = observedInsetRight.current;
      if (opening) {
        const drawing = stage.querySelector("svg g.zoom");
        const viewport = scroller.current !== null && scroller.current.clientWidth > 0 && scroller.current.clientHeight > 0
          ? scroller.current : stage;
        let hasBox = false;
        let hasRealBBox = false;
        if (drawing instanceof SVGGraphicsElement && typeof drawing.getBBox === "function") {
          hasRealBBox = true;
          try {
            const box = drawing.getBBox();
            if (box.height > 0 && box.width > 0) {
              hasBox = true;
              stage.style.setProperty("--diagram-aspect", String(box.width / box.height));
              if (sequence) {
                stage.style.setProperty("--sequence-content-height", `${Math.ceil(box.height * SEQUENCE_READING_SCALE)}px`);
              } else {
                stage.style.setProperty("--diagram-natural-height", `${Math.ceil(box.height * C4_READING_SCALE) + 56}px`);
                const reading = embedded ? changeReadingHeight(stage, drawing, box) : undefined;
                if (reading !== undefined) stage.style.setProperty("--diagram-reading-height", `${reading + CONTROL_STRIP_HEIGHT}px`);
              }
            }
          } catch {
            // Detached or headless SVG environments skip getBBox sizing.
            hasRealBBox = false;
          }
        }
        // Wait until both the SVG drawing and its visible viewport (e.g. a
        // newly opened mobile sheet dialog) have real dimensions before
        // completing the initial fit. The viewer fits its own drawing when its
        // first size arrives, so the page fits after that same resize event.
        if (hasRealBBox && (!sized || !hasBox || viewport.clientWidth <= 0 || viewport.clientHeight <= 0)) {
          return;
        }
        opening = false;
        openResizeObserver?.disconnect();
        openResizeObserver = undefined;
        // Read the updated stage size and fit before the reader can zoom.
        fitDiagramCentered(stage, scroller.current, diagram, {
          sequence, fitWhole: fitWhole.current, insetRight,
          embedded,
        });
        setReady(true);
      } else if (addedMark !== undefined) {
        if (panned.current || userZoomed.current) {
          revealDiagramMark(stage, scroller.current, addedMark, insetRight);
        } else {
          fitDiagramCentered(stage, scroller.current, diagram, {
            sequence, fitWhole: false, insetRight,
            embedded,
          });
        }
      }
      priorMarks = marks;
      if (marks.selected.length > 0 || observedKey.current === undefined) shownKey = observedKey.current;
      shownDrawing = picture;
      setSmallLabels(smallestDiagramLabel(stage) < READABLE_LABEL_SIZE);
      if (stage.dataset.embedded === undefined && cardSlot.current !== null) {
        placeDiagramCard(cardSlot.current, stage, insetRight);
      }
    };
    const observer = new MutationObserver(measure);
    observer.observe(stage, { subtree: true, childList: true, attributes: true, attributeFilter: ["transform", "class"] });
    let openResizeObserver: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      openResizeObserver = new ResizeObserver(() => {
        sized = stage.clientWidth > 0 && stage.clientHeight > 0;
        if (opening) measure();
      });
      openResizeObserver.observe(stage);
    }
    measureDiagram.current = measure;
    measure();
    return () => {
      measureDiagram.current = undefined;
      openResizeObserver?.disconnect();
      observer.disconnect();
    };
  }, [sequence, snapshot.model_json, compact]);

  // Choosing the selected service again asks to see it, even though the
  // selection stays the same.
  const chooseInDiagram = (key: string | null) => {
    select(key ?? undefined);
    const stage = host.current;
    if (key === null || key !== selectedKey || stage === null || sequence || fitWhole.current) return;
    const { selected } = diagramInteractionMarks(stage);
    const mark = selected.find((part) => part.matches("g.node")) ?? selected[0];
    if (mark !== undefined) revealDiagramMark(stage, scroller.current, mark, viewportInsetRight);
  };

  // The viewer highlights a pressed service before the page selects it, so the
  // diagram is measured again once the selection is known.
  useEffect(() => {
    observedKey.current = selectedKey;
    measureDiagram.current?.();
  }, [selectedKey]);

  // Refit or re-center the diagram bidirectionally whenever its container
  // resizes (desktop <-> phone transitions or split-pane drags), preserving any
  // explicit user zoom level while keeping the drawing visible inside the stage.
  useEffect(() => {
    if (!ready) return;
    const stage = host.current;
    if (stage === null) return;
    let { width: lastWidth, height: lastHeight } = diagramFrameSize(stage, scroller.current);
    let frame = 0;
    const handleResize = () => {
      const { width, height } = diagramFrameSize(stage, scroller.current);
      const view = viewTransition.current;
      if (width <= 0 || height <= 0) return;
      if (view.pending === undefined && Math.abs(width - lastWidth) < 2 && Math.abs(height - lastHeight) < 2) return;
      const prevWidth = lastWidth;
      const prevHeight = lastHeight;
      lastWidth = width;
      lastHeight = height;
      refitDiagramOnResize(stage, scroller.current, {
        prevWidth,
        prevHeight,
        sequence,
        fitWhole: fitWhole.current,
        userZoomed: userZoomed.current,
        hasPanned: panned.current,
        insetRight: viewportInsetRight,
        embedded,
        before: view.pending,
      });
      if (view.pending !== undefined && view.inline !== undefined) {
        view.expanded = readDiagramViewport(stage, scroller.current);
      }
      view.pending = undefined;
      setSmallLabels(smallestDiagramLabel(stage) < READABLE_LABEL_SIZE);
      if (stage.dataset.embedded === undefined && cardSlot.current !== null) {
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
    resizeViewport.current = handleResize;
    let resizeObserver: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      resizeObserver = new ResizeObserver(scheduleResize);
      resizeObserver.observe(stage);
    }
    window.addEventListener("resize", scheduleResize);
    return () => {
      resizeViewport.current = undefined;
      if (frame !== 0) window.cancelAnimationFrame(frame);
      resizeObserver?.disconnect();
      window.removeEventListener("resize", scheduleResize);
    };
  }, [ready, sequence, compact, viewportInsetRight]);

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

  const proposes = props.proposed !== undefined &&
    props.proposed.elements.length + props.proposed.relationships.length > 0;
  // Model exports an option's saved drawing, without what it adds, changes or removes.
  const exportsSavedOnly = proposes ||
    props.proposed !== undefined && Object.keys(props.diffMarks ?? {}).length > 0;
  // An option that only adds can have nothing in its saved drawing to download.
  const downloadable = view === undefined || !exportsSavedOnly || view.hasSavedDrawing;

  async function download() {
    setExportError(null);
    setExporting(true);
    try {
      let svg: string | undefined;
      if (drawsAgreement) {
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

  const toggleMaximize = () => changeMaximized(!maximized);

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
  const legendSpace = sequence ? null : (
    <div className="model-legend-space" data-embedded={effectiveEmbedded ? "true" : undefined}>
      {view === undefined ? null : <DiagramLegend legend={view.legend} embedded={effectiveEmbedded} proposes={proposes} />}
    </div>
  );
  // Maximized, the control strip has room for the key, and the drawing gets the key's row.
  const keyInStrip = embedded && maximized;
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
            {caption === null ? null : <figcaption>{caption}</figcaption>}
            {smallLabels ? <LinkButton variant="text" data-diagram-read onClick={zoomToReadLabels}>
              Zoom to read labels
            </LinkButton> : null}
            <div className="workspace-actions">
              {headerControls}
              {useArrangement && arrangement.editing ? (
                <Button variant="ghost" disabled={!ready || resetting} onClick={() => void resetArrangement()}>
                  {resetting ? "Resetting…" : "Reset layout"}
                </Button>
              ) : null}
              {sequence || arrangement?.editing ? null : (
                <Button variant={actionVariant} onClick={() => {
                  setReady(false);
                  setFullDetails(compact);
                }}>{compact ? "Full details" : "Compact"}</Button>
              )}
              {downloadable ? <Button variant={actionVariant} disabled={!ready || exporting} onClick={() => void download()}>
                {exporting ? "Preparing SVG…" : exportsSavedOnly ? "Download SVG without proposed changes" : "Download SVG"}
              </Button> : null}
              <Button
                ref={maximizeButton}
                variant={actionVariant}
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
            data-control-strip={embedded ? "true" : undefined}
            data-option-preview={props.proposed === undefined ? undefined : "true"}
            data-diagram-ready={ready ? "true" : undefined}
            data-diagram-full={fullDiagram ? "true" : undefined}
            data-diagram-presentation={props.presentation}
          >
            <div className="ui-diagram-scroll" ref={scroller}
              role="region" aria-label={sequence ? "Scroll sequence" : "Scroll diagram"}>
              <ModelViewer {...props} highlightedKeys={effectiveHighlightedKeys} modelJson={snapshot.model_json} key={compact ? "names" : "details"} ref={viewer} icons={false} nameOnly={compact}
                selectedKey={selectedKey ?? null} onSelect={chooseInDiagram}
                minimumMarkedStrokeWidth={1.5}
                layoutJson={useArrangement ? arrangement.saved : undefined}
                onSaveLayout={captureArrangement === undefined ? undefined : (view, layout) => {
                  captureArrangement(view, JSON.stringify(layout));
                }} />
            </div>
            {keyInStrip ? legendSpace : null}
            {effectiveEmbedded && embeddedAction !== undefined ? (
              <div className="ui-diagram-embedded-action">{embeddedAction}</div>
            ) : null}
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
        {keyInStrip ? null : legendSpace}
        {exportError === null ? null : <p role="alert">{exportError}</p>}
        {effectiveEmbedded ? selectionCard : null}
      </figure>
    </>
  );
}

// DiagramLegend renders miniature C4 role, arrow, and diff swatches for only the
// visual types present in the currently displayed diagram view.
function DiagramLegend({ legend, embedded, proposes }: { legend: LegendData; embedded: boolean; proposes: boolean }) {
  // The same line styles as the drawing, where a proposed addition is dashed.
  const dashes = { added: proposes ? "4 2.5" : undefined, changed: "4.5 2.25", removed: "1.5 2" };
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
                  strokeDasharray={dashes[mark]} />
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

// readDiagramView inspects the active Model view so the legend lists only the
// element kinds, relationship types, and diff marks actually visible on screen,
// and the page knows whether the saved view has anything to download.
function readDiagramView(
  json: string,
  viewKey: string,
  diffMarks: ModelViewerProps["diffMarks"],
  proposed?: ModelViewerProps["proposed"],
): DiagramViewFacts {
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return UNREADABLE_VIEW;
  }
  if (!isRecord(design) || !isRecord(design.model) || !isRecord(design.views)) {
    return UNREADABLE_VIEW;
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
  if (activeView === undefined) return UNREADABLE_VIEW;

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
  const hasSavedDrawing = visibleKeys.size > 0;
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
    legend: {
      roles: LEGEND_ROLES.filter((role) => presentRoles.has(role.tag)),
      edges: LEGEND_EDGES.filter((edge) => presentEdges.has(edge.tag)),
      marks: DIFF_MARK_META.map(({ mark }) => mark).filter((mark) => presentMarks.has(mark)),
    },
    hasSavedDrawing,
  };
}
