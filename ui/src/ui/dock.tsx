// The dock keeps a companion view below the workspace bar, with accessible
// tabs, keyboard resizing, and an expanded view.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Tabs } from "radix-ui";
import { Icon } from "./icon";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

// syncWorkspaceDockMetrics publishes the live dock height and visible stage
// height onto the workspace host so sticky rails, file bars, and scrollable
// code/overview panels stay bounded above the open dock across drag-resizes,
// tab switches, and viewport changes.
export function syncWorkspaceDockMetrics(dock: HTMLElement | null): () => void {
  const host = dock?.parentElement;
  if (dock === null || host === null || host === undefined) return () => {};
  const update = () => {
    const dockHeight = Math.ceil(dock.getBoundingClientRect().height);
    if (dockHeight > 0) {
      host.style.setProperty("--workspace-dock-h", `${dockHeight}px`);
    }
    const stage = host.querySelector<HTMLElement>(":scope > main");
    const stageHeight = stage === null ? 0 : Math.floor(stage.getBoundingClientRect().height);
    if (stageHeight > 0) {
      host.style.setProperty("--stage-avail-h", `${stageHeight}px`);
    }
  };
  update();
  if (typeof ResizeObserver === "undefined") {
    return () => {
      host.style.removeProperty("--workspace-dock-h");
      host.style.removeProperty("--stage-avail-h");
    };
  }
  const observer = new ResizeObserver(update);
  observer.observe(dock);
  observer.observe(host);
  const stage = host.querySelector<HTMLElement>(":scope > main");
  if (stage !== null) observer.observe(stage);
  return () => {
    observer.disconnect();
    host.style.removeProperty("--workspace-dock-h");
    host.style.removeProperty("--stage-avail-h");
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
  label: string;
  value: T;
  tabs: readonly DockTab<T>[];
  onChange: (tab: T) => void;
  onClose: () => void;
}

// Dock shows one tab at a time and lets the person resize or expand its panel.
export function Dock<T extends string>({ label, value, tabs, onChange, onClose }: DockProps<T>) {
  const pane = useRef<HTMLElement>(null);
  const drag = useRef<{ y: number; height: number } | null>(null);
  const [expanded, setExpanded] = useState(false);
  const [height, setHeight] = useState<number>();
  const maxHeight = () => Math.max(180, Math.floor(window.innerHeight * 0.78));
  const defaultHeight = value === "models" ? Math.min(maxHeight(), 520) : Math.min(maxHeight(), 364);
  const resize = (pixels: number) => setHeight(Math.min(maxHeight(), Math.max(180, pixels)));
  useIsomorphicLayoutEffect(() => syncWorkspaceDockMetrics(pane.current), []);

  return (
    <aside ref={pane} id="highbay-agents" className="ui-dock" aria-label={label}
      data-tab={value} data-expanded={expanded} style={expanded ? undefined : { height }}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        // Menus rendered outside the dock handle their own Escape.
        if (!(event.target instanceof Element) || !event.currentTarget.contains(event.target)) return;
        if (event.target.closest("[data-terminal-input]") !== null) return;
        onClose();
      }}>
      {!expanded ? (
        <div className="ui-dock-grip" tabIndex={0} role="separator" aria-label={`Resize ${label}`}
          aria-orientation="horizontal" aria-valuemin={180} aria-valuemax={maxHeight()}
          aria-valuenow={height ?? defaultHeight}
          onPointerDown={(event) => {
            if (event.button !== 0 || pane.current === null) return;
            drag.current = { y: event.clientY, height: pane.current.clientHeight };
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onLostPointerCapture={() => { drag.current = null; }}
          onPointerMove={(event) => {
            if (drag.current !== null) resize(drag.current.height + drag.current.y - event.clientY);
          }}
          onKeyDown={(event) => {
            if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
            event.preventDefault();
            resize((pane.current?.clientHeight ?? defaultHeight) + (event.key === "ArrowUp" ? 24 : -24));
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
          <button type="button" className="ui-dock-window" onClick={() => setExpanded(!expanded)}
            aria-label={(expanded ? "Restore " : "Maximize ") + label}>
            <Icon name={expanded ? "restore" : "maximize"} />
          </button>
          <button id="highbay-dock-close" type="button" className="ui-dock-window" onClick={onClose} aria-label={"Close " + label}>
            <Icon name="close" />
          </button>
        </header>
        {tabs.map((tab) => (
          <Tabs.Content className="ui-dock-content" key={tab.id} value={tab.id} forceMount hidden={tab.id !== value}>
            <DockTabActive.Provider value={tab.id === value}>{tab.content}</DockTabActive.Provider>
          </Tabs.Content>
        ))}
      </Tabs.Root>
    </aside>
  );
}
