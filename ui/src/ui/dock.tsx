// The dock keeps a companion view below the workspace bar, with accessible
// tabs, keyboard resizing, and an expanded view.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Tabs } from "radix-ui";
import { Icon } from "./icon";
import { usePresence } from "./motion";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

// syncWorkspaceDockMetrics publishes the open dock's rendered height onto the
// workspace host so CSS derives --stage-avail-h from one measured owner across
// initial paint, drag-resizes, tab switches, and viewport changes.
export function syncWorkspaceDockMetrics(dock: HTMLElement | null): () => void {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return () => {};
  const update = () => {
    const dockHeight = Math.ceil(dock.getBoundingClientRect().height);
    if (dockHeight > 0) {
      host.style.setProperty("--workspace-dock-h", `${dockHeight}px`);
    }
  };
  update();
  if (typeof ResizeObserver === "undefined") {
    return () => {
      host.style.removeProperty("--workspace-dock-h");
    };
  }
  const observer = new ResizeObserver(update);
  observer.observe(dock);
  return () => {
    observer.disconnect();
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

// maximumDockHeight keeps enough of the workspace visible while resizing.
function maximumDockHeight(): number {
  return Math.max(180, Math.floor(window.innerHeight * 0.78));
}

// boundedDockHeight applies the same limits to pointer and keyboard resizing.
function boundedDockHeight(pixels: number): number {
  return Math.min(maximumDockHeight(), Math.max(180, pixels));
}

// Dock keeps the closed panel visible only while its exit motion runs.
export function Dock<T extends string>(props: DockProps<T>) {
  const pane = useRef<HTMLElement>(null);
  const { mounted, state } = usePresence(props.open, pane);
  return mounted ? <DockPanel {...props} pane={pane} state={state} /> : null;
}

// DockPanel owns the current panel's dimensions and tab interactions.
function DockPanel<T extends string>({
  open, label, value, tabs, headerExtra, onChange, onClose, pane, state,
}: DockProps<T> & { pane: React.RefObject<HTMLElement | null>; state: "open" | "closing" }) {
  const [drag, setDrag] = useState<{ pointerID: number; y: number; height: number }>();
  const [expanded, setExpanded] = useState(false);
  const [height, setHeight] = useState<number>();
  const defaultHeight = value === "models"
    ? Math.min(maximumDockHeight(), 520)
    : value === "channel"
      ? Math.min(maximumDockHeight(), 504)
      : Math.min(maximumDockHeight(), 348);
  useIsomorphicLayoutEffect(() => syncWorkspaceDockMetrics(pane.current), []);

  if (!open && drag !== undefined) setDrag(undefined);

  useIsomorphicLayoutEffect(() => {
    if (drag === undefined) return;
    const gesture = new AbortController();
    const resize = (event: PointerEvent) => {
      if (event.pointerId !== drag.pointerID) return;
      if ((event.buttons & 1) === 0) {
        setDrag(undefined);
        return;
      }
      setHeight(boundedDockHeight(drag.height + drag.y - event.clientY));
    };
    const finish = (event: PointerEvent) => {
      if (event.pointerId === drag.pointerID) setDrag(undefined);
    };
    // The pointer's path can leave the dock as its edge moves, even if capture is lost.
    window.addEventListener("pointermove", resize, { signal: gesture.signal });
    window.addEventListener("pointerup", finish, { signal: gesture.signal });
    window.addEventListener("pointercancel", finish, { signal: gesture.signal });
    window.addEventListener("blur", () => setDrag(undefined), { signal: gesture.signal });
    return () => gesture.abort();
  }, [drag]);

  return (
    <aside ref={pane} id="highbay-agents" className="ui-dock" aria-label={label}
      data-state={state} inert={!open} data-tab={value} data-expanded={expanded}
      data-dragging={drag !== undefined || undefined} style={expanded ? undefined : { height }}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        // Menus rendered outside the dock handle their own Escape.
        if (!(event.target instanceof Element) || !event.currentTarget.contains(event.target)) return;
        if (event.target.closest("[data-terminal-input]") !== null) return;
        onClose();
      }}>
      {!expanded ? (
        <div className="ui-dock-grip" tabIndex={0} role="separator" aria-label={`Resize ${label}`}
          aria-orientation="horizontal" aria-valuemin={180} aria-valuemax={maximumDockHeight()}
          aria-valuenow={height ?? defaultHeight}
          onPointerDown={(event) => {
            if (event.button !== 0 || drag !== undefined || pane.current === null) return;
            event.preventDefault();
            event.currentTarget.focus({ preventScroll: true });
            setDrag({ pointerID: event.pointerId, y: event.clientY, height: pane.current.offsetHeight });
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onKeyDown={(event) => {
            if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
            event.preventDefault();
            const pixels = (pane.current?.offsetHeight ?? defaultHeight) + (event.key === "ArrowUp" ? 24 : -24);
            setHeight(boundedDockHeight(pixels));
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
