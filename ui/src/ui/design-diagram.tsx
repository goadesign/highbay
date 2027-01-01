// The workspace uses one viewer for proposal, flow, and project diagrams,
// paired with the DDD 4-corner collision-avoiding selection card, fullscreen
// maximize/restore, readable sequence sizing, and dynamic SVG legend.
import React, { useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { ModelViewer, type DrawnItem, type ModelViewerHandle, type ModelViewerProps } from "@goadesign/model-viewer";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import { isRecord } from "../domain/model-items";
import { replyUnconfirmed } from "../transport";
import { AgreedDiagramExportContext } from "./agreed-diagram-export";
import {
  DIFF_MARK_META, DiagramSelectionCard, diagramSelection, keepSelectionInView, placeDiagramCard, selectionShows,
  type DiagramSnapshot,
} from "./diagram-card";
import {
  C4_READING_SCALE, SEQUENCE_READING_SCALE, computeCenteredZoomLayout,
  changeReadingHeight, computeDiagramFit, computeResizedDiagramState, diagramInteractionMarks, fitDiagramCentered, fittedDiagramView,
  newDiagramInteractionMark, readDiagramViewport, readingZoomAnchor, readingZoomFactor, refitDiagramOnResize,
  revealDiagramMark, sameDiagramViewport, viewBeforeResize, zoomDiagramCentered,
  type DiagramViewportPosition, type DiagramZoomAnchor,
} from "./diagram-layout";
import { ROLE_SILHOUETTES, diagramLegendData, type LegendData } from "./diagram-legend";
import { useClientLayoutEffect, useDiagramRoom } from "./diagram-room";
import { Icon } from "./icon";
import { usePresence } from "./motion";
import { Button, LinkButton } from "./primitives";

export { computeCenteredZoomLayout, computeDiagramFit, computeResizedDiagramState };

// CONTROL_STRIP_HEIGHT is the row of controls below an embedded drawing, with
// its line and the stage's borders.
const CONTROL_STRIP_HEIGHT = 39;

interface DesignDiagramProps extends Pick<ModelViewerProps,
  "presentation" | "highlightedKeys" | "diffMarks" | "proposed"> {
  scope: string;
  viewKey: string;
  embedded?: boolean;
  embeddedAction?: React.ReactNode;
  header?: { caption: string | null; actionVariant: "ghost" | "secondary" };
  headerControls?: React.ReactNode;
  // Reports what the viewer drew, and null while there is no drawing.
  onDrawnItems?: (items: readonly DrawnItem[] | null) => void;
  snapshot: DiagramSnapshot;
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onAskSelection?: (subject: string) => void;
  selection?: { key?: string; onChange: (key?: string) => void };
  focusSelection?: { token: number; onReturnFocus?: () => boolean };
  // The arrangement Architecture's editor shows in place of the snapshot's saved positions.
  arrangement?: { shown: string; editing?: boolean; onChange?: (viewKey: string, layoutJson: string) => void };
  // True while the Independent review overlay pane covers the stage's
  // right edge. Fits centre the diagram in the uncovered remainder,
  // measured from the pane's own rectangle (diagram-room.ts) so the pane's
  // CSS width is the only place that number lives.
  overlayOpen?: boolean;
}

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
  onAskSelection, selection, focusSelection, arrangement, overlayOpen = false, onDrawnItems, ...props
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
  // lastView is the diagram's last handled size and where the person stood in it.
  // The browser can move the scroll in a resized frame before that is reported.
  const lastView = useRef({ width: 0, height: 0, left: 0, top: 0 });
  // moveView makes every move the page itself makes, such as a zoom, and records
  // where it leaves the person. The browser reports the scroll only later, when the
  // same action can already have resized the diagram.
  const moveView = useCallback(<Result,>(move: () => Result): Result => {
    const result = move();
    const { scrollLeft: left = 0, scrollTop: top = 0 } = scroller.current ?? {};
    lastView.current = { ...lastView.current, left, top };
    return result;
  }, []);
  const revealSelection = useCallback(
    () => moveView(() => keepSelectionInView(host.current, cardSlot.current)), [moveView],
  );
  const viewTransition = useRef<{
    inline?: DiagramViewportPosition;
    expanded?: DiagramViewportPosition;
    pending?: DiagramViewportPosition;
  }>({});
  // How far the pane around the diagram was scrolled before the diagram left it.
  const scrolledPanes = useRef<readonly { pane: Element; top: number }[]>([]);
  const resizeViewport = useRef<(() => void) | undefined>(undefined);
  const [fullDetails, setFullDetails] = useState(true);
  const [maximized, setMaximized] = useState(false);
  const maximizePresence = usePresence(maximized, backdrop);
  const [ready, setReady] = useState(false);
  // What the viewer drew, or null while it has no finished drawing.
  const [drawnItems, setDrawnItems] = useState<readonly DrawnItem[] | null>(null);
  const reportDrawnItems = useCallback((items: readonly DrawnItem[] | null) => {
    setDrawnItems(items);
    onDrawnItems?.(items);
  }, [onDrawnItems]);
  const [smallLabels, setSmallLabels] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [previewKey, setPreviewKey] = useState<string>();
  const selectedKey = selection === undefined ? previewKey : selection.key;
  const select = selection === undefined ? setPreviewKey : selection.onChange;
  const selected = selectedKey === undefined ? undefined : diagramSelection(snapshot, selectedKey, props.proposed);
  const sequence = props.presentation === "sequence";
  const effectiveEmbedded = embedded && !maximized;
  const detailsLayout = useDiagramRoom(host, {
    embedded: effectiveEmbedded, maximized, overlayOpen, ready,
  });
  // The maximized view carries its own caption with the picker behind it.
  const caption = header === undefined || maximized ? scope : header.caption;
  const actionVariant = maximized ? "ghost" : header?.actionVariant ?? "ghost";
  const compact = !sequence && !arrangement?.editing && !fullDetails;
  const fullDiagram = !effectiveEmbedded && !sequence;
  // A full spatial diagram keeps the positions saved with the design it draws.
  // Sequence, Compact and option previews place their own items.
  const positioned = !sequence && !compact && props.proposed === undefined;
  const layoutJson = positioned ? arrangement?.shown ?? snapshot.layout_json : undefined;
  const captureArrangement = positioned ? arrangement?.onChange : undefined;
  const legend = useMemo(
    () => sequence || drawnItems === null ? undefined : diagramLegendData(drawnItems),
    [sequence, drawnItems],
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
  const hasSelection = selected !== undefined;
  const selectionPresence = usePresence(hasSelection, cardSlot);
  const observedKey = useRef(selectedKey);
  const measureDiagram = useRef<(() => void) | undefined>(undefined);
  const cardDetails = selected === undefined ? undefined : { selected, diffMark: props.diffMarks?.[selected.itemKey] };
  const lastCardDetails = useRef(cardDetails);
  useClientLayoutEffect(() => {
    if (cardDetails !== undefined) lastCardDetails.current = cardDetails;
  }, [cardDetails]);

  const refitDiagram = useCallback(() => {
    resizeViewport.current?.();
    revealSelection();
  }, [revealSelection]);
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
    if (next) {
      const panes: { pane: Element; top: number }[] = [];
      for (let pane = figure.current?.parentElement ?? null; pane !== null; pane = pane.parentElement) {
        if (pane.scrollTop > 0) panes.push({ pane, top: pane.scrollTop });
      }
      scrolledPanes.current = panes;
    }
    setMaximized(next);
    // The diagram and its details fill the pane again before this frame is painted.
    if (!next) window.requestAnimationFrame(() => {
      for (const { pane, top } of scrolledPanes.current) pane.scrollTop = top;
      maximizeButton.current?.focus({ preventScroll: true });
    });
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

  // A maximized diagram, or one that now ends at the open review, resizes in
  // place before the next frame is painted.
  useClientLayoutEffect(() => {
    if (ready) resizeViewport.current?.();
  }, [maximized, overlayOpen, ready]);

  // The viewer marks a proposal's changes after its first fit. Frame the drawing
  // around them once it is ready.
  useClientLayoutEffect(() => {
    const stage = host.current;
    const diagram = viewer.current;
    if (!ready || stage === null || diagram === null) return;
    moveView(() => fitDiagramCentered(stage, scroller.current, diagram, { sequence, fitWhole: fitWhole.current, embedded }));
    if (stage.dataset.embedded === undefined && cardSlot.current !== null) placeDiagramCard(cardSlot.current, stage);
  }, [ready, sequence, compact]);

  const applyZoom = useCallback((factor: number, anchor?: DiagramZoomAnchor) => {
    const stage = host.current;
    if (stage === null || !moveView(() => zoomDiagramCentered(
      stage, scroller.current, factor, panned.current, sequence, anchor,
    ))) return false;
    userZoomed.current = true;
    fitWhole.current = false;
    setSmallLabels(readingZoomFactor(stage) !== undefined);
    if (!effectiveEmbedded && cardSlot.current !== null) placeDiagramCard(cardSlot.current, stage);
    return true;
  }, [sequence, effectiveEmbedded]);

  // Enlarge the labels in one step, keeping a visible selected item anchored
  // when possible. Focus the existing return-to-fit control as the link hides.
  const zoomToReadLabels = () => {
    const stage = host.current;
    if (stage === null) return;
    const factor = readingZoomFactor(stage);
    if (factor === undefined) return;
    const startsSequence = sequence && !userZoomed.current && !panned.current;
    const anchor = readingZoomAnchor(stage, startsSequence);
    if (applyZoom(factor, anchor)) {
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
      moveView(() => fitDiagramCentered(stage, scroller.current, diagram, {
        sequence, fitWhole: true, embedded,
      }));
      setSmallLabels(readingZoomFactor(stage) !== undefined);
      if (!effectiveEmbedded && cardSlot.current !== null) placeDiagramCard(cardSlot.current, stage);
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
  }, [applyZoom, sequence, effectiveEmbedded]);

  useEffect(() => {
    const stage = host.current;
    if (stage === null) return;
    panned.current = false;
    userZoomed.current = false;
    let opening = true;
    let sized = typeof ResizeObserver === "undefined";
    let priorMarks = diagramInteractionMarks(stage);
    // The viewer can draw before it marks the selection, which then still counts as new.
    let shownKey = priorMarks.selected.length > 0 ? observedKey.current : undefined;
    let shownDrawing = stage.querySelector("svg");
    // The viewer can mark a change after its first drawing, and a selected call
    // can need more room than the first one, so each new set of marks sets the
    // least height again.
    const reserveReadingHeight = () => {
      const drawing = stage.querySelector("svg g.zoom");
      if (!embedded || sequence || !(drawing instanceof SVGGraphicsElement) || typeof drawing.getBBox !== "function") return;
      const reading = changeReadingHeight(stage, drawing, drawing.getBBox());
      if (reading === undefined) figure.current?.style.removeProperty("--diagram-reading-height");
      else figure.current?.style.setProperty("--diagram-reading-height", `${reading + CONTROL_STRIP_HEIGHT}px`);
    };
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
      const framed = opening;
      if (!opening && (addedMark !== undefined || marks.selected.length === 0 && priorMarks.selected.length > 0)) reserveReadingHeight();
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
        if (hasBox) reserveReadingHeight();
        openResizeObserver?.disconnect();
        openResizeObserver = undefined;
        // Read the updated stage size and fit before the reader can zoom.
        moveView(() => fitDiagramCentered(stage, scroller.current, diagram, {
          sequence, fitWhole: fitWhole.current,
          embedded,
        }));
        setReady(true);
      } else if (addedMark !== undefined && (marks.selected.length === 0 || picture !== shownDrawing)) {
        if (panned.current || userZoomed.current) {
          moveView(() => revealDiagramMark(stage, scroller.current, addedMark));
        } else {
          fitDiagramCentered(stage, scroller.current, diagram, {
            sequence, fitWhole: false,
            embedded,
          });
          // The details can have shortened the drawing already. This fit used its
          // new size, so record that size too.
          lastView.current = fittedDiagramView(stage, scroller.current);
        }
      }
      if (marks.selected.length > 0 && readingSpatially && (framed || addedMark !== undefined)) {
        const before = readDiagramViewport(stage, scroller.current);
        // Opening the details can shorten the drawing. It scrolls over what no
        // longer fits, at the same scale and place, before the item is revealed.
        if (before !== undefined && fittedDiagramView(stage, scroller.current).height < lastView.current.height - 1) {
          refitDiagramOnResize(stage, scroller.current, before, {
            sequence, fitWhole: false, userZoomed: userZoomed.current, hasPanned: true, embedded,
          });
          lastView.current = fittedDiagramView(stage, scroller.current);
        }
        revealSelection();
      }
      priorMarks = marks;
      // The page can change its selection before the viewer repaints it.
      if (marks.selected.length > 0 === (observedKey.current !== undefined)) shownKey = observedKey.current;
      shownDrawing = picture;
      setSmallLabels(readingZoomFactor(stage) !== undefined);
      if (stage.dataset.embedded === undefined && cardSlot.current !== null) {
        placeDiagramCard(cardSlot.current, stage);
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
    if (key === null || key !== selectedKey || sequence || fitWhole.current) return;
    revealSelection();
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
    lastView.current = fittedDiagramView(stage, scroller.current);
    const isLastSize = ({ width, height }: { width: number; height: number }) =>
      Math.abs(width - lastView.current.width) < 2 && Math.abs(height - lastView.current.height) < 2;
    // The browser also reports a scroll when it moves the view in a resized frame.
    const keepPlace = () => {
      const view = fittedDiagramView(stage, scroller.current);
      if (isLastSize(view)) lastView.current = view;
    };
    let frame = 0;
    const handleResize = () => {
      const size = fittedDiagramView(stage, scroller.current);
      const view = viewTransition.current;
      if (size.width <= 0 || size.height <= 0) return;
      if (view.pending === undefined && isLastSize(size)) return;
      const before = view.pending ?? viewBeforeResize(stage, scroller.current, lastView.current);
      if (before === undefined) return;
      const followsSelection = view.pending === undefined && !sequence && selectionShows(stage, scroller.current, before);
      refitDiagramOnResize(stage, scroller.current, before, {
        sequence,
        fitWhole: fitWhole.current,
        userZoomed: userZoomed.current,
        hasPanned: panned.current,
        embedded,
      });
      if (view.pending !== undefined && view.inline !== undefined) {
        view.expanded = readDiagramViewport(stage, scroller.current);
      }
      view.pending = undefined;
      if (followsSelection) keepSelectionInView(stage, cardSlot.current);
      lastView.current = fittedDiagramView(stage, scroller.current);
      setSmallLabels(readingZoomFactor(stage) !== undefined);
      if (stage.dataset.embedded === undefined && cardSlot.current !== null) {
        placeDiagramCard(cardSlot.current, stage);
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
    const viewport = scroller.current;
    viewport?.addEventListener("scroll", keepPlace, { passive: true });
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
      viewport?.removeEventListener("scroll", keepPlace);
      window.removeEventListener("resize", scheduleResize);
    };
  }, [ready, sequence, compact]);

  // Re-place floating details whenever the selection changes or the diagram's room does.
  useEffect(() => {
    if (detailsLayout !== "over" || !hasSelection) return;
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
      // The open Agents panel takes its height from the page's main area.
      const page = stage.closest("main");
      if (page !== null) resizeObserver.observe(page);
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
  }, [detailsLayout, hasSelection, selectedKey, maximized]);

  async function resetArrangement() {
    if (viewer.current === null || resetting) return;
    setResetting(true);
    try {
      await viewer.current.resetLayout();
    } finally {
      setResetting(false);
    }
  }

  // Model exports an option's saved drawing, without what it adds, changes or removes.
  const exportsSavedOnly = props.proposed !== undefined &&
    props.proposed.elements.length + props.proposed.relationships.length + Object.keys(props.diffMarks ?? {}).length > 0;
  // An option that only adds can have nothing in its saved drawing to download.
  const downloadable = !exportsSavedOnly || drawnItems === null || drawnItems.some(({ proposed }) => !proposed);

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
          setExportError(replyUnconfirmed(exported) ? "Highbay didn’t get the diagram to download. Try Download again." : exported.message);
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
      layout={detailsLayout}
      snapshot={snapshot}
      stageRef={host}
      showSource={props.showSource}
      address={address}
      onNavigate={onNavigate}
      onAskSelection={onAskSelection}
      focusSelection={focusSelection}
      refitDiagram={refitDiagram}
      onClear={() => select(undefined)}
    />
  ) : null;
  const legendSpace = sequence ? null : (
    <div className="model-legend-space" data-embedded={effectiveEmbedded ? "true" : undefined}>
      {legend === undefined ? null : <DiagramLegend legend={legend} embedded={effectiveEmbedded} />}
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
        data-details-layout={detailsLayout}
      >
        {effectiveEmbedded ? null : (
          <div className="ui-diagram-head">
            {caption === null ? null : <figcaption>{caption}</figcaption>}
            {smallLabels ? <LinkButton variant="text" data-diagram-read onClick={zoomToReadLabels}>
              Zoom to read labels
            </LinkButton> : null}
            <div className="workspace-actions">
              {headerControls}
              {positioned && arrangement?.editing ? (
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
                onDrawnItems={sequence ? undefined : reportDrawnItems}
                layoutJson={layoutJson}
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
          {effectiveEmbedded || keyInStrip ? null : legendSpace}
        </div>
        {effectiveEmbedded && !keyInStrip ? legendSpace : null}
        {exportError === null ? null : <p role="alert">{exportError}</p>}
        {effectiveEmbedded ? selectionCard : null}
      </figure>
    </>
  );
}

// DiagramLegend renders miniature C4 role, arrow, and diff swatches for only the
// visual types present in the currently displayed diagram view.
function DiagramLegend({ legend, embedded }: { legend: LegendData; embedded: boolean }) {
  // The same line styles as the drawing, where a proposed addition is dashed.
  const dashes = { added: legend.proposedAddedMark ? "4 2.5" : undefined, changed: "4.5 2.25", removed: "1.5 2" };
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
            <path d="M1 6H15" fill="none" stroke={edge.stroke} strokeWidth={edge.tag === "Proposed" ? "1.6" : undefined}
              strokeDasharray={edge.dash} />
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
