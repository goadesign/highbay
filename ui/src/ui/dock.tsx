// The dock keeps a companion view below the workspace bar, with accessible
// tabs, keyboard resizing, and an expanded view.
import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Tabs } from "radix-ui";
import { Icon } from "./icon";
import { usePresence } from "./motion";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;
const dockHeightKey = "highbay.agents.dock-height";

interface DockSize {
  height: number;
  minimum: number;
  maximum: number;
}

// syncWorkspaceDockMetrics measures the panel once for both the stage's
// reserved space and the keyboard separator's current value.
function syncWorkspaceDockMetrics(dock: HTMLElement | null, reportSize: (size: DockSize) => void): () => void {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return () => {};
  const update = () => {
    const dockHeight = Math.ceil(dock.getBoundingClientRect().height);
    if (dockHeight === 0) return;
    host.style.setProperty("--workspace-dock-h", `${dockHeight}px`);
    if (dock.dataset.state !== "open" || dock.dataset.expanded === "true") return;
    const style = window.getComputedStyle(dock);
    const minimum = Number.parseFloat(style.minBlockSize);
    const maximum = Number.parseFloat(style.maxBlockSize);
    if (Number.isFinite(minimum) && Number.isFinite(maximum)) {
      reportSize({ height: dock.offsetHeight, minimum: Math.round(minimum), maximum: Math.round(Math.max(minimum, maximum)) });
    }
  };
  update();
  const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(update);
  observer?.observe(dock);
  // The bounds can change when the capped default renders at the same height.
  window.addEventListener("resize", update);
  return () => {
    observer?.disconnect();
    window.removeEventListener("resize", update);
    host.style.removeProperty("--workspace-dock-h");
  };
}

// DockTabActive tells portaled controls whether their anchor is visible.
export const DockTabActive = React.createContext(true);

interface DockTab<T extends string> {
  id: T;
  label: string;
  content: React.ReactNode;
}

interface DockProps<T extends string> {
  open: boolean;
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
  try {
    const height = Number(window.localStorage.getItem(dockHeightKey));
    return Number.isSafeInteger(height) && height > 0 ? height : undefined;
  } catch {
    return undefined;
  }
}

// saveDockHeight saves a completed resize, or removes the preference on reset.
function saveDockHeight(height: number | undefined) {
  try {
    if (height === undefined) window.localStorage.removeItem(dockHeightKey);
    else window.localStorage.setItem(dockHeightKey, String(height));
  } catch {
    // Resizing still works until reload when browser storage is unavailable.
  }
}

function boundedDockHeight(pixels: number, size: DockSize): number {
  return Math.min(size.maximum, Math.max(size.minimum, Math.round(pixels)));
}

// Dock keeps the closed panel visible only while its exit motion runs.
export function Dock<T extends string>(props: DockProps<T>) {
  const pane = useRef<HTMLElement>(null);
  const [preferredHeight, setPreferredHeight] = useState(storedDockHeight);
  const { mounted, state } = usePresence(props.open, pane);
  const setHeight = useCallback((height: number | undefined) => {
    setPreferredHeight(height);
    saveDockHeight(height);
  }, []);
  return mounted ? (
    <DockPanel {...props} pane={pane} state={state} preferredHeight={preferredHeight} onHeightChange={setHeight} />
  ) : null;
}

// DockPanel owns the current panel's dimensions and tab interactions.
function DockPanel<T extends string>({
  open, label, value, tabs, headerExtra, onChange, onClose, pane, state, preferredHeight, onHeightChange,
}: DockProps<T> & {
  pane: React.RefObject<HTMLElement | null>;
  state: "open" | "closing";
  preferredHeight: number | undefined;
  onHeightChange: (height: number | undefined) => void;
}) {
  const [drag, setDrag] = useState<{ pointerID: number; y: number; start: DockSize }>();
  const [dragHeight, setDragHeight] = useState<number>();
  const [expanded, setExpanded] = useState(false);
  const [size, setSize] = useState<DockSize>();
  useIsomorphicLayoutEffect(() => syncWorkspaceDockMetrics(pane.current, setSize), [pane]);

  if (!open && drag !== undefined) {
    setDrag(undefined);
    setDragHeight(undefined);
  }

  useIsomorphicLayoutEffect(() => {
    if (drag === undefined) return;
    const gesture = new AbortController();
    let height = drag.start.height;
    const finish = () => {
      if (height !== drag.start.height) onHeightChange(height);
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
  }, [drag, onHeightChange]);

  return (
    <aside ref={pane} id="highbay-agents" className="ui-dock" aria-label={label}
      data-state={state} inert={!open} data-tab={value} data-expanded={expanded}
      data-dragging={drag !== undefined || undefined}
      style={expanded || !open ? undefined : { height: dragHeight ?? preferredHeight }}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        // Menus rendered outside the dock handle their own Escape.
        if (!(event.target instanceof Element) || !event.currentTarget.contains(event.target)) return;
        if (event.target.closest("[data-terminal-input]") !== null) return;
        onClose();
      }}>
      {!expanded ? (
        <div className="ui-dock-grip" tabIndex={0} role="separator" aria-label={`Resize ${label}`}
          aria-orientation="horizontal" aria-valuemin={size?.minimum} aria-valuemax={size?.maximum}
          aria-valuenow={size?.height}
          title="Drag to resize. Double-click to reset."
          onDoubleClick={() => onHeightChange(undefined)}
          onPointerDown={(event) => {
            if (event.button !== 0 || drag !== undefined || size === undefined) return;
            event.preventDefault();
            event.currentTarget.focus({ preventScroll: true });
            setDrag({ pointerID: event.pointerId, y: event.clientY, start: size });
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onKeyDown={(event) => {
            if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
            if (size === undefined) return;
            event.preventDefault();
            const pixels = size.height + (event.key === "ArrowUp" ? 24 : -24);
            onHeightChange(boundedDockHeight(pixels, size));
          }} />
      ) : null}
      <Tabs.Root value={value} className="ui-dock-tabs" onValueChange={(next) => {
        const selected = tabs.find((tab) => tab.id === next);
        if (selected !== undefined) onChange(selected.id);
      }}>
        <header className="ui-dock-header">
          <Tabs.List aria-label={label} className="ui-dock-tab-list">
            {tabs.map((tab) => <Tabs.Trigger key={tab.id} value={tab.id} className="ui-dock-tab">{tab.label}</Tabs.Trigger>)}
          </Tabs.List>
          {headerExtra === undefined ? null : <div className="ui-dock-extra">{headerExtra}</div>}
          <button type="button" className="ui-dock-window" onClick={() => setExpanded(!expanded)}
            aria-label={(expanded ? "Restore " : "Maximize ") + label}>
            <Icon name={expanded ? "restore" : "maximize"} />
          </button>
          <button id="highbay-dock-close" type="button" className="ui-dock-window" onClick={onClose} aria-label={"Close " + label}>
            <Icon name="close" />
          </button>
        </header>
        {tabs.map((tab) => (
          <Tabs.Content className="ui-dock-content" key={tab.id} value={tab.id}
            forceMount hidden={tab.id !== value} inert={!open || tab.id !== value}>
            <DockTabActive.Provider value={open && tab.id === value}>{tab.content}</DockTabActive.Provider>
          </Tabs.Content>
        ))}
      </Tabs.Root>
    </aside>
  );
}
