// Accessible resizable two-pane split layout with pointer drag, keyboard
// adjustment, double-click reset, localStorage persistence, and mobile collapse.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";

export interface SplitPaneProps {
  storageKey: string;
  layout?: "full" | "content" | "workbench";
  defaultRatio?: number;
  minRatio?: number;
  maxRatio?: number;
  label: string;
  primary?: React.ReactNode;
  secondary?: React.ReactNode;
}

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

// SplitPane arranges two side-by-side desktop panes with a resizable separator
// and stacks into a single column at mobile widths (<= 900px) via CSS.
export function SplitPane({
  storageKey,
  layout = "full",
  defaultRatio = 0.44,
  minRatio = 0.24,
  maxRatio = 0.76,
  label,
  primary,
  secondary,
}: SplitPaneProps) {
  const clamp = (value: number) => Math.min(maxRatio, Math.max(minRatio, value));
  const [ratio, setRatio] = useState<number>(() => clamp(readStoredRatio(storageKey, defaultRatio)));
  const [dragging, setDragging] = useState(false);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const ratioRef = useRef(ratio);
  ratioRef.current = ratio;

  useEffect(() => {
    setRatio(clamp(readStoredRatio(storageKey, defaultRatio)));
  }, [storageKey, defaultRatio, minRatio, maxRatio]);

  const hasPrimary = primary !== undefined && primary !== null;
  const hasSecondary = secondary !== undefined && secondary !== null;
  const hasBoth = hasPrimary && hasSecondary;

  useIsomorphicLayoutEffect(() => {
    const node = containerRef.current;
    if (node === null) return;
    const left = Math.round(ratio * 1000);
    const right = Math.max(1, 1000 - left);
    node.style.setProperty("--split-left", `${left}fr`);
    node.style.setProperty("--split-right", `${right}fr`);
  }, [ratio, hasBoth]);

  const commit = (next: number, persist: boolean) => {
    const clamped = clamp(next);
    ratioRef.current = clamped;
    setRatio(clamped);
    if (persist) writeStoredRatio(storageKey, clamped);
  };

  const ratioFromClientX = (clientX: number): number | undefined => {
    const rect = containerRef.current?.getBoundingClientRect();
    if (rect === undefined || rect.width <= 0) return undefined;
    return (clientX - rect.left) / rect.width;
  };

  const percent = Math.round(ratio * 100);
  const minPercent = Math.round(minRatio * 100);
  const maxPercent = Math.round(maxRatio * 100);

  // Keep primary, handle, and secondary in fixed child slots so mounting or
  // unmounting one optional pane (such as an async outline) never remounts its
  // sibling or resets its scroll position.
  return (
    <div
      ref={containerRef}
      className="ui-split-pane"
      data-layout={layout}
      data-single={hasBoth ? undefined : "true"}
      data-dragging={hasBoth && dragging ? "true" : undefined}
    >
      {hasPrimary ? primary : null}
      {hasBoth ? (
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label={label}
          aria-valuemin={minPercent}
          aria-valuemax={maxPercent}
          aria-valuenow={percent}
          tabIndex={0}
          className="ui-split-handle"
          title="Drag to resize panes. Double-click to reset."
          onPointerDown={(event) => {
            if (event.button !== 0) return;
            event.preventDefault();
            setDragging(true);
            event.currentTarget.setPointerCapture?.(event.pointerId);
            const next = ratioFromClientX(event.clientX);
            if (next !== undefined) commit(next, false);
          }}
          onPointerMove={(event) => {
            if (!dragging) return;
            const next = ratioFromClientX(event.clientX);
            if (next !== undefined) commit(next, false);
          }}
          onPointerUp={(event) => {
            if (!dragging) return;
            setDragging(false);
            if (event.currentTarget.hasPointerCapture?.(event.pointerId)) {
              event.currentTarget.releasePointerCapture(event.pointerId);
            }
            writeStoredRatio(storageKey, ratioRef.current);
          }}
          onPointerCancel={() => {
            if (!dragging) return;
            setDragging(false);
            writeStoredRatio(storageKey, ratioRef.current);
          }}
          onLostPointerCapture={() => {
            if (!dragging) return;
            setDragging(false);
            writeStoredRatio(storageKey, ratioRef.current);
          }}
          onDoubleClick={() => commit(defaultRatio, true)}
          onKeyDown={(event) => {
            const step = event.shiftKey ? 0.1 : 0.03;
            switch (event.key) {
              case "ArrowLeft":
                event.preventDefault();
                commit(ratioRef.current - step, true);
                break;
              case "ArrowRight":
                event.preventDefault();
                commit(ratioRef.current + step, true);
                break;
              case "Home":
                event.preventDefault();
                commit(minRatio, true);
                break;
              case "End":
                event.preventDefault();
                commit(maxRatio, true);
                break;
              case "Enter":
              case "0":
                event.preventDefault();
                commit(defaultRatio, true);
                break;
            }
          }}
        />
      ) : null}
      {hasSecondary ? secondary : null}
    </div>
  );
}

function readStoredRatio(storageKey: string, fallback: number): number {
  if (typeof window === "undefined") return fallback;
  try {
    const raw = window.localStorage.getItem(storageKey);
    if (raw === null) return fallback;
    const parsed = Number.parseFloat(raw);
    return Number.isFinite(parsed) ? parsed : fallback;
  } catch {
    return fallback;
  }
}

function writeStoredRatio(storageKey: string, ratio: number) {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(storageKey, ratio.toFixed(4));
  } catch {
    // Private browsing or quota errors keep resizing working in memory.
  }
}
