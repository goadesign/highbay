// The open Agents panel shares one set of tabs and one resize control. It
// opens below the stage, or at the stage's right on a window wide enough to
// keep the stage readable beside it (dock.css), where it shares that place
// with an open detail pane (pane-slot.ts).
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Tabs } from "radix-ui";
import { saveStoredValue, storedValue } from "../browser-storage";
import { Icon } from "./icon";
import { usePresence } from "./motion";
import { reportAgentsDocked, useAgentsWaiting, useSetAsideDetail, type SetAsideDetail } from "./pane-slot";
import { workspaceScrollReset } from "./stage";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;
const dockSizeKeys = {
  height: "highbay.agents.dock-height",
  width: "highbay.agents.dock-width",
};
const openingHeight = "--dock-opening-height";
const preferredWidthProperty = "--dock-preferred-width";
const workspaceWidthProperty = "--dock-workspace-width";
const closeTopProperty = "--dock-close-top";
// channelHeight is the height Project channel needs below the stage for its
// reading room and composer (team.css). It raises the panel's normal height
// (dock.css) for every tab until the panel closes.
const channelHeight = "--dock-channel-height";

// workspaceStage identifies the reading surface above an open Agents panel.
const workspaceStage = "#highbay-workspace-view > main";

type DockAxis = keyof typeof dockSizeKeys;
type DockPreference = Record<DockAxis, number | undefined>;

interface DockSize {
  axis: DockAxis;
  pixels: number;
  minimum: number;
  maximum: number;
}

// fittedIn records where each panel's automatic opening height was fitted:
// below the stage or as the phone's sheet (--dock-place, dock.css). A height
// the person dragged is never recorded, so it stays in every place.
// awaitingFit holds panels that opened at the right or that the window moved
// from the place of their fit. Moving is not an opening: another tab keeps
// the chosen or default height, and Activity fits its cards again when it
// next shows, since cards side by side below the stage need less height than
// the same cards stacked on a phone.
const fittedIn = new WeakMap<HTMLElement, string>();
const awaitingFit = new WeakSet<HTMLElement>();

// measureWorkspaceDock reports the visible edge's limits to the resize control.
// The stage gives up height below it or width at its right, as set in dock.css.
function measureWorkspaceDock(dock: HTMLElement | null, reportSize: (size?: DockSize) => void) {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return;
  const style = window.getComputedStyle(dock);
  const place = style.getPropertyValue("--dock-place").trim();
  const normalOpen = !dock.hidden && dock.dataset.state === "open" && dock.dataset.expanded !== "true";
  // Freeze the open workspace width while closing so returning body's classic
  // scrollbar gutter never narrows a max-width right panel and a closing
  // bottom panel keeps its open right edge.
  if (normalOpen && host.clientWidth > 0) {
    host.style.setProperty(workspaceWidthProperty, `${host.clientWidth}px`);
  }
  if (place === "right") {
    if (dock.style.getPropertyValue(openingHeight) === "") awaitingFit.add(dock);
    host.style.setProperty("--workspace-dock-h", "0px");
    // Freeze the open viewport top while closing so a global notice above
    // the workspace stays uncovered on exit.
    if (normalOpen && dock.offsetHeight > 0) {
      dock.style.setProperty(closeTopProperty, `${Math.round(dock.getBoundingClientRect().top)}px`);
    }
    const minimum = Number.parseFloat(style.minInlineSize);
    const maximum = Number.parseFloat(style.maxInlineSize);
    reportSize(normalOpen && Number.isFinite(minimum) && Number.isFinite(maximum)
      ? { axis: "width", pixels: dock.offsetWidth, minimum, maximum } : undefined);
    return;
  }
  dock.style.removeProperty(closeTopProperty);
  let dockHeight = dock.offsetHeight;
  if (dockHeight === 0) {
    if (dock.hidden) host.style.removeProperty("--workspace-dock-h");
    reportSize(undefined);
    return;
  }
  const normalPanel = normalOpen && style.position !== "fixed";
  const fitted = fittedIn.get(dock);
  if (normalPanel && fitted !== undefined && fitted !== place) {
    dock.style.removeProperty(openingHeight);
    fittedIn.delete(dock);
    awaitingFit.add(dock);
    dockHeight = dock.offsetHeight;
  }
  // Below the stage, the panel's normal height (dock.css) shows Project
  // channel's composer under the conversation's reading room: the channel's
  // rows need this much beyond the channel's own box, which keeps the panel's
  // padding. Measuring before the opening height is recorded lets the other
  // tabs of the same opening keep that height. data-fitting holds the reading
  // room while the height is measured, even if the person is writing
  // (team.css), so focus never changes the height. A height the person chose
  // still wins, and a phone keeps its sheet's opening height.
  if (place === "sheet") dock.style.removeProperty(channelHeight);
  else if (normalPanel && dock.dataset.tab === "channel" && dock.style.getPropertyValue("--dock-preferred-height") === "") {
    const channel = dock.querySelector<HTMLElement>(".ui-dock-content:not([hidden]) .workspace-channel");
    if (channel !== null) {
      dock.style.removeProperty(channelHeight);
      dock.setAttribute("data-fitting", "");
      const needed = dock.offsetHeight + channel.scrollHeight - channel.clientHeight;
      dock.removeAttribute("data-fitting");
      dock.style.setProperty(channelHeight, `${needed}px`);
      dockHeight = dock.offsetHeight;
    }
  }
  // Fit Activity to its cards when it opens. Other tabs may display a
  // taller minimum, so keep the chosen height before applying that floor.
  const fitsActivity = dock.dataset.tab === "activity" && !dock.hasAttribute("data-terminal");
  if (normalPanel && dock.style.getPropertyValue(openingHeight) === "" && (fitsActivity || !awaitingFit.has(dock))) {
    awaitingFit.delete(dock);
    let initialHeight = dock.style.getPropertyValue("--dock-preferred-height") || `${dockHeight}px`;
    if (fitsActivity) {
      const content = dock.querySelector<HTMLElement>(".ui-dock-content:not([hidden])");
      const cards = content?.querySelector<HTMLElement>(".activity-panel-content:not([hidden]) > .activity-panel-details");
      if (cards) {
        // Measure only the visible list and leave room for controls outside it.
        dock.style.setProperty(openingHeight, "auto");
        const naturalHeight = dock.offsetHeight - cards.clientHeight + cards.scrollHeight;
        initialHeight = `${Math.min(dockHeight, naturalHeight)}px`;
      }
    }
    dock.style.setProperty(openingHeight, initialHeight);
    fittedIn.set(dock, place);
    dockHeight = dock.offsetHeight;
  }
  host.style.setProperty("--workspace-dock-h", `${dockHeight}px`);
  if (!normalPanel) {
    reportSize(undefined);
    return;
  }
  const minimum = Math.min(dockHeight, Number.parseFloat(style.getPropertyValue("--dock-resize-minimum")));
  // The stage above gives the panel its content height but keeps its
  // padding, so a short window displays less than the stylesheet's maximum.
  // The control reports only a height the panel can show.
  let maximum = Number.parseFloat(style.maxBlockSize);
  const stage = host.querySelector<HTMLElement>(":scope > main");
  if (stage !== null) {
    const stageStyle = window.getComputedStyle(stage);
    const stageContent = stage.clientHeight - Number.parseFloat(stageStyle.paddingTop) - Number.parseFloat(stageStyle.paddingBottom);
    maximum = Math.min(maximum, Math.floor(dockHeight + Math.max(0, stageContent)));
  }
  reportSize(Number.isFinite(minimum) && Number.isFinite(maximum)
    ? { axis: "height", pixels: dockHeight, minimum, maximum: Math.max(minimum, Math.round(maximum)) }
    : undefined);
}

function syncWorkspaceDockMetrics(dock: HTMLElement | null, reportSize: (size?: DockSize) => void): () => void {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return () => {};
  const update = () => measureWorkspaceDock(dock, reportSize);
  update();
  const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(update);
  observer?.observe(dock);
  // Observe the workspace's outside size so changing its dock reservation
  // cannot itself trigger a new width measurement.
  observer?.observe(host, { box: "border-box" });
  window.addEventListener("resize", update);
  return () => {
    observer?.disconnect();
    window.removeEventListener("resize", update);
    dock.style.removeProperty(openingHeight);
    dock.style.removeProperty(closeTopProperty);
    host.style.removeProperty("--workspace-dock-h");
    host.style.removeProperty(workspaceWidthProperty);
  };
}

// DockTabActive tells tab content and portaled controls whether their tab is visible.
export const DockTabActive = React.createContext(true);

interface DockTab<T extends string> {
  id: T;
  label: React.ReactNode;
  content: React.ReactNode;
}

interface DockProps<T extends string> {
  open: boolean;
  expanded: boolean;
  terminal?: boolean;
  hidden: boolean;
  label: string;
  value: T;
  tabs: readonly DockTab<T>[];
  // status is live text about the panel's subject, shown after the tabs so
  // its changing length never moves a tab or a header control.
  status?: React.ReactNode;
  headerExtra?: React.ReactNode;
  onChange: (tab: T) => void;
  onClose: () => void;
}

// storedDockSize restores a preferred dimension before CSS applies
// the current viewport's limits.
function storedDockSize(axis: DockAxis): number | undefined {
  const pixels = Number(storedValue(dockSizeKeys[axis]));
  return Number.isSafeInteger(pixels) && pixels > 0 ? pixels : undefined;
}

function boundedDockSize(pixels: number, size: DockSize): number {
  return Math.min(size.maximum, Math.max(size.minimum, Math.round(pixels)));
}

// Dock keeps the closed panel visible only while its exit motion runs.
export function Dock<T extends string>(props: DockProps<T>) {
  const pane = useRef<HTMLElement>(null);
  const [preferred, setPreferred] = useState<DockPreference>(() => ({
    height: storedDockSize("height"), width: storedDockSize("width"),
  }));
  const { mounted, state } = usePresence(props.open, pane);
  const waiting = useAgentsWaiting();
  const hidden = props.hidden || waiting;
  const docked = props.open && !props.expanded;
  useStageScroll(props.open && !hidden);
  useIsomorphicLayoutEffect(() => {
    reportAgentsDocked(docked);
    return () => reportAgentsDocked(false);
  }, [docked]);
  const setPreference = useCallback((axis: DockAxis, pixels: number | undefined) => {
    setPreferred((current) => ({ ...current, [axis]: pixels }));
    saveStoredValue(dockSizeKeys[axis], pixels === undefined ? null : String(pixels));
  }, []);
  return mounted ? (
    <DockPanel {...props} hidden={hidden} pane={pane} state={state}
      preferred={preferred} onSizeChange={setPreference} />
  ) : null;
}

// The page body scrolls when Agents is collapsed. The stage scrolls above an
// open panel. Carry the reader's offset between those two scroll containers.
function useStageScroll(docked: boolean) {
  const reading = useRef<{ docked: boolean; top: number; stage: HTMLElement | null }>({
    docked: false, top: 0, stage: null,
  });
  useIsomorphicLayoutEffect(() => {
    const view = document.getElementById("highbay-workspace-view");
    const stage = view?.querySelector<HTMLElement>(":scope > main");
    const body = document.body;
    if (!view || !stage || !body) return;
    const current = reading.current;
    const scroller = docked ? stage : body;
    const switching = current.docked !== docked;
    if (switching && current.stage === stage) {
      scroller.scrollTop = current.top;
    } else {
      current.top = scroller.scrollTop;
    }
    current.docked = docked;
    current.stage = stage;
    if (switching && docked) {
      const editor = document.activeElement;
      if (editor instanceof HTMLElement && stage.contains(editor) &&
          (editor.isContentEditable || editor.matches("textarea, input:not([type=button])"))) {
        const covered = editor.getBoundingClientRect().bottom - stage.getBoundingClientRect().bottom;
        if (covered > 0) {
          scroller.scrollTop += covered + 12;
          current.top = scroller.scrollTop;
        }
      }
    }
    // A taller viewport can clamp the restored position near the end. The
    // resulting scroll event should not replace the offset before reopening.
    let observedTop = scroller.scrollTop;
    // A route can replace main while Agents stays open. Listen on the
    // document and accept events only from the current reading surface.
    const remember = (event: Event) => {
      const target = event.target;
      if (!(target instanceof HTMLElement)) return;
      if (docked ? !target.matches(workspaceStage) : target !== body) return;
      const activeStage = docked ? target : view.querySelector<HTMLElement>(":scope > main");
      if (activeStage === null) return;
      const top = target.scrollTop;
      if (activeStage === current.stage && top === observedTop) return;
      observedTop = top;
      current.top = top;
      current.stage = activeStage;
    };
    const resetReading = () => {
      current.top = 0;
      observedTop = 0;
    };
    document.addEventListener("scroll", remember, { capture: true, passive: true });
    view.addEventListener(workspaceScrollReset, resetReading);
    return () => {
      document.removeEventListener("scroll", remember, true);
      view.removeEventListener(workspaceScrollReset, resetReading);
    };
  }, [docked]);
}

// DockPanel owns the current panel's dimensions and tab interactions.
function DockPanel<T extends string>({
  open, expanded, terminal, hidden, label, value, tabs, status, headerExtra, onChange, onClose, pane, state, preferred,
  onSizeChange,
}: DockProps<T> & {
  pane: React.RefObject<HTMLElement | null>;
  state: "open" | "closing";
  preferred: DockPreference;
  onSizeChange: (axis: DockAxis, pixels: number | undefined) => void;
}) {
  const [drag, setDrag] = useState<{ pointerID: number; origin: number; axis: DockAxis; startPixels: number }>();
  const [dragTarget, setDragTarget] = useState<number>();
  const [size, setSize] = useState<DockSize>();
  const canResize = open && !expanded && !hidden && size !== undefined;
  const right = size?.axis === "width";
  // Pointer capture alone leaves the fitted layout in place. Only a size
  // preview replaces it, until the pointer returns to its starting position.
  const dragPixels = canResize && drag?.axis === size.axis && dragTarget !== undefined
    ? boundedDockSize(dragTarget, size) : undefined;
  const setAside = useSetAsideDetail();
  const statusID = "ui-dock-status-" + React.useId().replace(/[^a-zA-Z0-9]/g, "");
  const width = (right ? dragPixels : undefined) ?? preferred.width;
  // Keep one width on the workspace so the dock and stage use the same CSS bounds.
  useIsomorphicLayoutEffect(() => {
    const host = pane.current?.parentElement;
    if (host === undefined || host === null || width === undefined) return;
    host.style.setProperty(preferredWidthProperty, `${width}px`);
    return () => { host.style.removeProperty(preferredWidthProperty); };
  }, [pane, width]);

  const reportSize = useCallback((next?: DockSize) => {
    setSize((current) => current?.axis === next?.axis && current?.pixels === next?.pixels &&
      current?.minimum === next?.minimum && current?.maximum === next?.maximum ? current : next);
  }, []);
  useIsomorphicLayoutEffect(() => syncWorkspaceDockMetrics(pane.current, reportSize), [pane, reportSize]);
  // Report the rendered size after applying a drag or a saved size. The
  // next input can arrive before the resize observer runs.
  useIsomorphicLayoutEffect(() => {
    if (state === "closing" && pane.current !== null) {
      pane.current.style.removeProperty(openingHeight);
      pane.current.style.removeProperty(channelHeight);
      fittedIn.delete(pane.current);
      awaitingFit.delete(pane.current);
    }
    measureWorkspaceDock(pane.current, reportSize);
  }, [pane, reportSize, state, value, terminal, expanded, hidden, preferred.height, preferred.width, dragPixels]);

  // Changing the width leaves the opening fit and the chosen height available
  // when the person returns to the bottom panel.
  const commitSize = useCallback((axis: DockAxis, pixels: number | undefined) => {
    if (axis === "height" && pane.current !== null) {
      fittedIn.delete(pane.current);
      if (pixels === undefined) pane.current.style.removeProperty(openingHeight);
      else pane.current.style.setProperty(openingHeight, `${pixels}px`);
    }
    onSizeChange(axis, pixels);
    if (axis === "height" && pixels === undefined) {
      window.requestAnimationFrame(() => measureWorkspaceDock(pane.current, reportSize));
    }
  }, [pane, onSizeChange, reportSize]);

  if (drag !== undefined && (!canResize || drag.axis !== size?.axis)) {
    setDrag(undefined);
    setDragTarget(undefined);
  }

  useIsomorphicLayoutEffect(() => {
    if (drag === undefined) return;
    const gesture = new AbortController();
    let pointerMoved = false;
    const finish = () => {
      if (pointerMoved) {
        measureWorkspaceDock(pane.current, (current) => {
          // The workspace can resize or move the dock with the pointer held.
          // Save only the displayed choice, and leave a passive clamp alone.
          if (current?.axis === drag.axis && current.pixels !== boundedDockSize(drag.startPixels, current)) {
            commitSize(drag.axis, current.pixels);
          }
        });
      }
      setDrag(undefined);
      setDragTarget(undefined);
    };
    const resize = (event: PointerEvent) => {
      if (event.pointerId !== drag.pointerID) return;
      if ((event.buttons & 1) === 0) {
        finish();
        return;
      }
      const position = drag.axis === "width" ? event.clientX : event.clientY;
      const delta = drag.origin - position;
      pointerMoved = delta !== 0;
      setDragTarget(pointerMoved ? drag.startPixels + delta : undefined);
    };
    const end = (event: PointerEvent) => {
      if (event.pointerId === drag.pointerID) finish();
    };
    // The pointer's path can leave the dock as its edge moves, even if capture is lost.
    window.addEventListener("pointermove", resize, { signal: gesture.signal });
    window.addEventListener("pointerup", end, { signal: gesture.signal });
    window.addEventListener("pointercancel", end, { signal: gesture.signal });
    window.addEventListener("blur", finish, { signal: gesture.signal });
    return () => gesture.abort();
  }, [drag, commitSize, pane]);

  const height = (!right ? dragPixels : undefined) ?? preferred.height;
  const panelStyle: React.CSSProperties & { "--dock-preferred-height"?: string } = open && !expanded && height !== undefined
    ? { "--dock-preferred-height": `${height}px` }
    : {};
  return (
    // An expanded panel stays marked while it closes, so it leaves the way it
    // came, down and at its full width, in either place (dock.css).
    <aside ref={pane} id="highbay-agents" className="ui-dock" aria-label={label}
      data-state={state} hidden={hidden} inert={!open || hidden} data-tab={value}
      data-terminal={terminal || undefined}
      data-expanded={expanded || undefined}
      data-dragging={dragPixels !== undefined || undefined}
      style={panelStyle}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        // Menus rendered outside the dock handle their own Escape.
        if (!(event.target instanceof Element) || !event.currentTarget.contains(event.target)) return;
        if (event.target.closest("[data-terminal-input]") !== null) return;
        event.preventDefault();
        event.stopPropagation();
        onClose();
      }}>
        <div className="ui-dock-grip" inert={!canResize} tabIndex={canResize ? 0 : -1} role="separator" aria-label={`Resize ${label}`}
          aria-controls="highbay-agents" aria-orientation={right ? "vertical" : "horizontal"}
          aria-valuemin={size?.minimum} aria-valuemax={size?.maximum} aria-valuenow={size?.pixels}
          title="Drag or use the arrow keys to resize. Press Enter or double-click to reset."
          onDoubleClick={() => { if (canResize && size !== undefined) commitSize(size.axis, undefined); }}
          onPointerDown={(event) => {
            if (event.button !== 0 || drag !== undefined || !canResize || size === undefined) return;
            event.preventDefault();
            event.currentTarget.focus({ preventScroll: true });
            setDrag({ pointerID: event.pointerId, origin: right ? event.clientX : event.clientY,
              axis: size.axis, startPixels: size.pixels });
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onKeyDown={(event) => {
            const increase = right ? "ArrowLeft" : "ArrowUp";
            const decrease = right ? "ArrowRight" : "ArrowDown";
            if (!canResize || size === undefined || ![increase, decrease, "Home", "End", "Enter"].includes(event.key)) return;
            event.preventDefault();
            if (event.key === "Enter") {
              commitSize(size.axis, undefined);
              return;
            }
            const pixels = event.key === "Home" ? size.minimum : event.key === "End" ? size.maximum
              : size.pixels + (event.key === increase ? 24 : -24);
            // Like a drag that ends where it started, a key that cannot move
            // the dock keeps its saved size.
            const bounded = boundedDockSize(pixels, size);
            if (bounded !== size.pixels) commitSize(size.axis, bounded);
          }} />
      <Tabs.Root value={value} className="ui-dock-tabs" onValueChange={(next) => {
        const selected = tabs.find((tab) => tab.id === next);
        if (selected !== undefined) onChange(selected.id);
      }}>
        <header className="ui-dock-header">
          <Tabs.List aria-label={label} className="ui-dock-tab-list">
            {tabs.map((tab) => <Tabs.Trigger key={tab.id} value={tab.id} className="ui-dock-tab"
              aria-describedby={status === undefined ? undefined : statusID}>{tab.label}</Tabs.Trigger>)}
          </Tabs.List>
          {status === undefined ? null : <p className="ui-dock-status" id={statusID}>{status}</p>}
          {headerExtra === undefined ? null : <div className="ui-dock-extra">{headerExtra}</div>}
          <button id="highbay-dock-close" type="button" className="ui-dock-window" onClick={onClose} aria-label={"Collapse " + label}>
            <Icon name="caret" />
          </button>
        </header>
        {setAside === undefined ? null : <SetAsideReturn detail={setAside} />}
        {tabs.map((tab) => (
          <Tabs.Content className="ui-dock-content" key={tab.id} value={tab.id}
            forceMount hidden={tab.id !== value} inert={!open || hidden || tab.id !== value}>
            <DockTabActive.Provider value={open && !hidden && tab.id === value}>{tab.content}</DockTabActive.Provider>
          </Tabs.Content>
        ))}
      </Tabs.Root>
    </aside>
  );
}

// SetAsideReturn names the detail pane waiting behind the docked panel and
// gives it the place back. A long file path keeps its file name and shortens
// its folders, so the link still says what returns.
function SetAsideReturn({ detail }: { detail: SetAsideDetail }) {
  const cut = detail.title.lastIndexOf("/") + 1;
  return (
    <button type="button" className="ui-dock-return" title={detail.title} onClick={detail.restore}>
      <span aria-hidden="true">‹</span>
      <span className="highbay-visually-hidden">Back to </span>
      {cut === 0 ? null : <span className="ui-dock-return-folder">{detail.title.slice(0, cut)}</span>}
      <span className="ui-dock-return-name">{detail.title.slice(cut)}</span>
    </button>
  );
}
