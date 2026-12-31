// Shared page stage frames keep solo forms, lead-and-rail decisions, wide
// design overviews, and split rehearsals on one centralized layout system.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { restoreDocumentReadingPlace } from "./document-reading-place";
import { motionDuration } from "./motion";

const NARROW_VIEWPORT_QUERY = "(max-width: 900px)";

// workspaceScrollReset tells docked reading surfaces when navigation has
// reset the workspace's scroll position.
export const workspaceScrollReset = "highbay:workspace-scroll-reset";

// resetWorkspaceScroll returns the page and stage to the top after navigation.
export function resetWorkspaceScroll(view: HTMLElement) {
  const scroller = document.scrollingElement ?? document.documentElement;
  if (scroller !== null) scroller.scrollTop = 0;
  if (document.body !== null) document.body.scrollTop = 0;
  view.scrollTop = 0;
  const stage = view.querySelector("main");
  if (stage !== null) stage.scrollTop = 0;
  view.dispatchEvent(new Event(workspaceScrollReset));
}

// isNarrowViewport checks whether the browser currently matches the workspace's
// single-column mobile breakpoint (max-width: 900px).
export function isNarrowViewport(): boolean {
  return typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia(NARROW_VIEWPORT_QUERY).matches
    : false;
}

// useNarrowViewport reports whether the browser matches the workspace's
// single-column mobile breakpoint (max-width: 900px). beforeChange lets a
// caller update its own view together with the new layout.
export function useNarrowViewport(beforeChange?: (narrow: boolean) => void): boolean {
  const [narrow, setNarrow] = useState(isNarrowViewport);
  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia(NARROW_VIEWPORT_QUERY);
    const update = () => {
      beforeChange?.(mq.matches);
      setNarrow(mq.matches);
    };
    update();
    mq.addEventListener("change", update);
    return () => mq.removeEventListener("change", update);
  }, [beforeChange]);
  return narrow;
}

export type StageLayout = "solo" | "split" | "overview" | "wide" | "project" | "recovery" | "inspect" | "walk";

interface WorkspaceStageProps {
  layout?: StageLayout;
  view?: string;
  section?: string;
  motionKey?: string;
  question?: boolean;
  readyWalk?: boolean;
  // proposalReadingKey ties a restored reading position to the proposal version it came from.
  proposalReadingKey?: string;
  children: React.ReactNode;
}

// WorkspaceStage is the single <main> frame owner across all workspace views.
export function WorkspaceStage({
  layout = "solo", view, section, motionKey, question, readyWalk, proposalReadingKey, children,
}: WorkspaceStageProps) {
  const frame = useRef<HTMLElement>(null);
  const previousMotionKey = useRef(motionKey);
  // Publish the stage's height for the panes that fill it while the Agents panel
  // is open (activity-panel.css). Only then does the stage scroll on its own, at a
  // height its content can't change. Otherwise it's as tall as its content.
  useLayoutEffect(() => {
    const element = frame.current;
    const view = element?.ownerDocument.defaultView;
    if (element === null || view == null) return;
    const measure = () => {
      if (view.getComputedStyle(element).overflowY === "auto") element.style.setProperty("--stage-h", `${element.clientHeight}px`);
    };
    measure();
    const observer = view.ResizeObserver === undefined ? undefined : new view.ResizeObserver(measure);
    observer?.observe(element);
    return () => observer?.disconnect();
  }, []);
  useLayoutEffect(() => {
    if (proposalReadingKey !== undefined) restoreDocumentReadingPlace(frame.current);
  });
  useLayoutEffect(() => {
    const previous = previousMotionKey.current;
    previousMotionKey.current = motionKey;
    const element = frame.current;
    if (motionKey === undefined || motionKey === previous || typeof element?.animate !== "function") return;
    const styles = getComputedStyle(element);
    const duration = motionDuration(styles, "--dur-short");
    if (!(duration > 0)) return;
    const motion = element.animate([{ opacity: 0.88 }, { opacity: 1 }], {
      duration,
      easing: styles.getPropertyValue("--ease-standard").trim(),
    });
    return () => motion.cancel();
  }, [motionKey]);

  if (layout === "walk") {
    return (
      <main ref={frame} className="walk-page" data-layout={layout} data-view={view} data-section={section}
        data-proposal-reading={proposalReadingKey}>
        {children}
      </main>
    );
  }
  if (layout === "inspect") {
    return (
      <main ref={frame} className="inspect-page" data-layout={layout} data-view={view} data-section={section}>
        {children}
      </main>
    );
  }
  return (
    <main ref={frame} className="workspace-main" data-layout={layout} data-view={view}
      data-section={section} data-question={question || undefined} data-ready-walk={readyWalk}
      data-proposal-reading={proposalReadingKey}>
      {children}
    </main>
  );
}

// StageLead holds the primary task column (heading, active card or progress, and primary action).
export function StageLead({ label, children }: { label?: string; children: React.ReactNode }) {
  return (
    <section className="stage-lead" aria-label={label}>
      {children}
    </section>
  );
}

// StageRail holds supporting context beside StageLead (submitted brief, flow context, or agreed scope).
export function StageRail({ title, label, action, children }: {
  title?: string;
  label?: string;
  action?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <aside className="stage-rail" aria-label={label ?? title}>
      {title === undefined ? null : action === undefined ? <h2 className="stage-eyebrow">{title}</h2> : (
        <div className="section-heading"><h2 className="stage-eyebrow">{title}</h2>{action}</div>
      )}
      {children}
    </aside>
  );
}
