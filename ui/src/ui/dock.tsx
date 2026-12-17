// The open Agents panel shares one set of tabs and one resize control.
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Tabs } from "radix-ui";
import { saveStoredValue, storedValue } from "../browser-storage";
import { Icon } from "./icon";
import { usePresence } from "./motion";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;
const dockHeightKey = "highbay.agents.dock-height";
const openingHeight = "--dock-opening-height";

interface DockSize {
  height: number;
  minimum: number;
  maximum: number;
}

// measureWorkspaceDock shares the height with the stage and the resize control.
function measureWorkspaceDock(dock: HTMLElement | null, reportSize: (size: DockSize) => void) {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return;
  let dockHeight = dock.offsetHeight;
  if (dockHeight === 0) {
    if (dock.hidden) host.style.removeProperty("--workspace-dock-h");
    return;
  }
  const style = window.getComputedStyle(dock);
  const normalPanel = dock.dataset.state === "open" && dock.dataset.expanded !== "true" && style.position !== "fixed";
  // Keep the chosen height across tabs and viewport changes. A tab may
  // display a taller minimum without changing that choice. With no choice,
  // fit Activity when it opens and retain that measurement across updates.
  if (normalPanel && dock.style.getPropertyValue(openingHeight) === "") {
    const preferredHeight = dock.style.getPropertyValue("--dock-preferred-height");
    if (preferredHeight === "" && dock.dataset.tab === "activity" && !dock.hasAttribute("data-terminal")) {
      const content = dock.querySelector<HTMLElement>(".ui-dock-content:not([hidden])");
      const cards = content?.querySelector<HTMLElement>(".activity-panel-details");
      if (content && cards) {
        // The list can overflow before its full content height is measured.
        dock.style.setProperty(openingHeight, "auto");
        const naturalHeight = dock.offsetHeight - content.clientHeight + cards.scrollHeight;
        dockHeight = Math.min(dockHeight, naturalHeight);
      }
    }
    dock.style.setProperty(openingHeight, preferredHeight || `${dockHeight}px`);
    dockHeight = dock.offsetHeight;
  }
  host.style.setProperty("--workspace-dock-h", `${dockHeight}px`);
  if (!normalPanel) return;
  const minimum = Math.min(dockHeight, Number.parseFloat(style.getPropertyValue("--dock-resize-minimum")));
  const maximum = Number.parseFloat(style.maxBlockSize);
  if (Number.isFinite(minimum) && Number.isFinite(maximum)) {
    reportSize({ height: dockHeight, minimum, maximum: Math.max(minimum, Math.round(maximum)) });
  }
}

function syncWorkspaceDockMetrics(dock: HTMLElement | null, reportSize: (size: DockSize) => void): () => void {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return () => {};
  const update = () => measureWorkspaceDock(dock, reportSize);
  update();
  const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(update);
  observer?.observe(dock);
  window.addEventListener("resize", update);
  return () => {
    observer?.disconnect();
    window.removeEventListener("resize", update);
    dock.style.removeProperty(openingHeight);
    host.style.removeProperty("--workspace-dock-h");
  };
}

// DockTabActive tells portaled controls whether their anchor is visible.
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
  headerExtra?: React.ReactNode;
  onChange: (tab: T) => void;
  onClose: () => void;
}

// storedDockHeight restores the user's preferred height before CSS applies
// the current viewport's limits.
function storedDockHeight(): number | undefined {
  const height = Number(storedValue(dockHeightKey));
  return Number.isSafeInteger(height) && height > 0 ? height : undefined;
}

function boundedDockHeight(pixels: number, size: DockSize): number {
  return Math.min(size.maximum, Math.max(size.minimum, Math.round(pixels)));
}

// Dock keeps the closed panel visible only while its exit motion runs.
export function Dock<T extends string>(props: DockProps<T>) {
  const pane = useRef<HTMLElement>(null);
  const [preferredHeight, setPreferredHeight] = useState(storedDockHeight);
  const { mounted, state } = usePresence(props.open, pane);
  useStageScroll(props.open && !props.hidden);
  const setHeight = useCallback((height: number | undefined) => {
    setPreferredHeight(height);
    saveStoredValue(dockHeightKey, height === undefined ? null : String(height));
  }, []);
  return mounted ? (
    <DockPanel {...props} pane={pane} state={state} preferredHeight={preferredHeight} onHeightChange={setHeight} />
  ) : null;
}

// The document scrolls when Agents is collapsed. The stage scrolls while it
// has a separate panel below it. Carry the same vertical offset between them.
function useStageScroll(docked: boolean) {
  const reading = useRef({ docked: false, top: 0 });
  useIsomorphicLayoutEffect(() => {
    const stage = document.querySelector<HTMLElement>("#highbay-workspace-view > main");
    const page = document.scrollingElement;
    if (stage === null || !page) return;
    const current = reading.current;
    const scroller = docked ? stage : page;
    if (current.docked !== docked) {
      scroller.scrollTop = current.top;
      current.docked = docked;
      const editor = document.activeElement;
      if (docked && editor instanceof HTMLElement && stage.contains(editor) &&
          (editor.isContentEditable || editor.matches("textarea, input:not([type=button])"))) {
        const covered = editor.getBoundingClientRect().bottom - stage.getBoundingClientRect().bottom;
        if (covered > 0) scroller.scrollTop += covered + 12;
      }
    }
    const remember = (event?: Event) => {
      if (event === undefined || event.target === (docked ? stage : document)) {
        current.top = scroller.scrollTop;
      }
    };
    remember();
    document.addEventListener("scroll", remember, { capture: true, passive: true });
    return () => document.removeEventListener("scroll", remember, true);
  }, [docked]);
}

// DockPanel owns the current panel's dimensions and tab interactions.
function DockPanel<T extends string>({
  open, expanded, terminal, hidden, label, value, tabs, headerExtra, onChange, onClose, pane, state, preferredHeight, onHeightChange,
}: DockProps<T> & {
  pane: React.RefObject<HTMLElement | null>;
  state: "open" | "closing";
  preferredHeight: number | undefined;
  onHeightChange: (height: number | undefined) => void;
}) {
  const [drag, setDrag] = useState<{ pointerID: number; y: number; start: DockSize }>();
  const [dragHeight, setDragHeight] = useState<number>();
  const [size, setSize] = useState<DockSize>();
  useIsomorphicLayoutEffect(() => syncWorkspaceDockMetrics(pane.current, setSize), [pane]);
  useIsomorphicLayoutEffect(() => {
    if (state === "closing") pane.current?.style.removeProperty(openingHeight);
    measureWorkspaceDock(pane.current, setSize);
  }, [pane, state, value, terminal]);

  const commitHeight = useCallback((height: number | undefined) => {
    if (height === undefined) pane.current?.style.removeProperty(openingHeight);
    else pane.current?.style.setProperty(openingHeight, `${height}px`);
    onHeightChange(height);
    if (height === undefined) window.requestAnimationFrame(() => measureWorkspaceDock(pane.current, setSize));
  }, [pane, onHeightChange]);

  if (!open && drag !== undefined) {
    setDrag(undefined);
    setDragHeight(undefined);
  }

  useIsomorphicLayoutEffect(() => {
    if (drag === undefined) return;
    const gesture = new AbortController();
    let height = drag.start.height;
    const finish = () => {
      if (height !== drag.start.height) commitHeight(height);
      setDrag(undefined);
      setDragHeight(undefined);
    };
    const resize = (event: PointerEvent) => {
      if (event.pointerId !== drag.pointerID) return;
      if ((event.buttons & 1) === 0) {
        finish();
        return;
      }
      height = boundedDockHeight(drag.start.height + drag.y - event.clientY, drag.start);
      setDragHeight(height);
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
  }, [drag, commitHeight]);

  const height = dragHeight ?? preferredHeight;
  const panelStyle: React.CSSProperties & { "--dock-preferred-height"?: string } = open && !expanded && height !== undefined
    ? { "--dock-preferred-height": `${height}px` }
    : {};
  return (
    <aside ref={pane} id="highbay-agents" className="ui-dock" aria-label={label}
      data-state={state} hidden={hidden} inert={!open || hidden} data-tab={value}
      data-terminal={terminal || undefined}
      data-expanded={open && expanded || undefined}
      data-dragging={drag !== undefined || undefined}
      style={panelStyle}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        // Menus rendered outside the dock handle their own Escape.
        if (!(event.target instanceof Element) || !event.currentTarget.contains(event.target)) return;
        if (event.target.closest("[data-terminal-input]") !== null) return;
        onClose();
      }}>
        <div className="ui-dock-grip" inert={expanded} tabIndex={expanded ? -1 : 0} role="separator" aria-label={`Resize ${label}`}
          aria-orientation="horizontal" aria-valuemin={size?.minimum} aria-valuemax={size?.maximum}
          aria-valuenow={size?.height}
          title="Drag to resize. Double-click to reset."
          onDoubleClick={() => commitHeight(undefined)}
          onPointerDown={(event) => {
            if (event.button !== 0 || drag !== undefined || size === undefined) return;
            event.preventDefault();
            event.currentTarget.focus({ preventScroll: true });
            setDragHeight(size.height);
            setDrag({ pointerID: event.pointerId, y: event.clientY, start: size });
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onKeyDown={(event) => {
            if (!["ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) return;
            if (size === undefined) return;
            event.preventDefault();
            const pixels = event.key === "Home" ? size.minimum : event.key === "End" ? size.maximum
              : size.height + (event.key === "ArrowUp" ? 24 : -24);
            // Like a drag that ends where it started, a key that cannot move
            // the dock keeps the saved height.
            const height = boundedDockHeight(pixels, size);
            if (height !== size.height) commitHeight(height);
          }} />
      <Tabs.Root value={value} className="ui-dock-tabs" onValueChange={(next) => {
        const selected = tabs.find((tab) => tab.id === next);
        if (selected !== undefined) onChange(selected.id);
      }}>
        <header className="ui-dock-header">
          <Tabs.List aria-label={label} className="ui-dock-tab-list">
            {tabs.map((tab) => <Tabs.Trigger key={tab.id} value={tab.id} className="ui-dock-tab">{tab.label}</Tabs.Trigger>)}
          </Tabs.List>
          {headerExtra === undefined ? null : <div className="ui-dock-extra">{headerExtra}</div>}
          <button id="highbay-dock-close" type="button" className="ui-dock-window" onClick={onClose} aria-label={"Collapse " + label}>
            <Icon name="caret" />
          </button>
        </header>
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
